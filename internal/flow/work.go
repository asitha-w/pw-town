package flow

// A Work is one DBOS workflow from what started it (a watch's finding, an overseer's ask, a job's
// schedule) to what it learned. It reads knowledge, the Mayor plans in the plan language, workers
// run the plan's steps as child workflows, the Mayor judges each round, and the overseer is asked
// through WaitForPerson when the Work needs them. Its row in town.work is what a person reads of
// it while it lives; when it ends, what it learned goes into the knowledge node work/<work-n>, a
// record of kind work keeps how it ended, and the row is deleted. Everything that can vary comes
// from a saved step or a child workflow, so a replay makes the same moves.

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/dbos-inc/dbos-transact-golang/dbos"
	"github.com/jackc/pgx/v5"
	"gopkg.in/yaml.v3"

	"github.com/asitha-w/pw-town/internal/api/client"
	"github.com/asitha-w/pw-town/internal/plan"
	"github.com/asitha-w/pw-town/internal/runes"
	"github.com/asitha-w/pw-town/internal/town"
	"github.com/asitha-w/pw-town/internal/watch"
)

// Where a Work comes from (town.work.source).
const (
	SourceWatch = "watch"
	SourceAsk   = "ask"
	SourceJob   = "job"
)

// The phases of a Work (state.phase), what a person reads it is doing.
const (
	PhaseStarting = "starting"
	PhasePlanning = "planning"
	PhaseRunning  = "running"
	PhaseJudging  = "judging"
	PhaseWaiting  = "waiting"
	PhaseLater    = "later"
	PhaseHeld     = "held" // the town is stopped (pw stop): it goes on after pw start
	// PhaseFollowing: after its answer it follows its change: a pull request to merge, then its
	// proof (docs/design/following-through.md)
	PhaseFollowing = "following"
)

// WorkIn is what starts a Work.
type WorkIn struct {
	Key    string   `json:"key"`
	Title  string   `json:"title"`
	Source string   `json:"source"`
	Watch  string   `json:"watch,omitempty"` // a finding's watch
	Job    string   `json:"job,omitempty"`   // a job's name
	Goal   string   `json:"goal"`
	Nodes  []string `json:"nodes,omitempty"`
	// A finding: its key, summary and details as the watch printed them (data, not instructions),
	// and what it tells the overseer.
	Finding string `json:"finding,omitempty"`
	Notify  string `json:"notify,omitempty"`
	// Quiet: the finding needs no worker (respond: false); the overseer is told, nobody plans.
	Quiet bool `json:"quiet,omitempty"`
	// Again: the overseer sent a finished Work of this key back (pw again).
	Again *Again `json:"again,omitempty"`
	// Hash: a finding's details as the watch printed them (watch.Finding.Hash), which settle it.
	Hash string `json:"hash,omitempty"`
	// Citizen: the Work runs as a citizen, one agent woken from its ledger (docs/design/citizens.md),
	// not as a planned Work.
	Citizen bool `json:"citizen,omitempty"`
}

// Again is what sends a finished Work's key round again: the finished Work's readable id, its
// knowledge node (WorkNode), which the new Work reads first, and what the overseer said was wrong.
type Again struct {
	Of    string `json:"of"`
	Node  string `json:"node,omitempty"`
	Words string `json:"words"`
}

// WorkOut is how a Work ended.
type WorkOut struct {
	Outcome string `json:"outcome"` // answered | verified | unanswered | stopped
	Reason  string `json:"reason,omitempty"`
	// Closed is how what followed the answer ended: done (the overseer replied done), no-reply
	// (nobody did), gone (its finding went), shown (its verify read showed it), unmerged (its pull
	// request closed unmerged), unverified (a change with nothing to prove it). Empty for an answer
	// that asked and changed nothing. Records before following through also hold unanswered.
	Closed string `json:"closed,omitempty"`
}

// StepIn is the agent workflow's input: one worker step or Mayor turn of a Work. Its run token is
// not in it: the runner claims it (POST /v1/runs/<run>/claim).
type StepIn struct {
	Run string `json:"run"` // the run's workflow id
	// Kind is which agent the run is: worker or mayor; the runner gives it that kind's skill. A
	// worker's role, when it has one, is its Profile.
	Kind     string     `json:"kind"`
	Prompt   string     `json:"prompt"`
	Profile  string     `json:"profile"`
	Settings town.Agent `json:"settings"`
	Uses     []string   `json:"uses,omitempty"`
}

// StepOut is what an agent workflow returns.
type StepOut struct {
	Outcome string          `json:"outcome"` // result | failed | parked
	Result  json.RawMessage `json:"result,omitempty"`
	Reason  string          `json:"reason,omitempty"`
	Notes   string          `json:"notes,omitempty"`
	// A parked worker's question (pw question); Leave: the refused call it asks leave for.
	Question string   `json:"question,omitempty"`
	Options  []string `json:"options,omitempty"`
	Leave    string   `json:"leave,omitempty"`
	// Wait: what a parked citizen waits for (pw wait).
	Wait *WaitFor `json:"wait,omitempty"`
}

// WaitFor is what a citizen waits for before a fresh agent goes on (pw wait): a pull request the
// Work opened to merge or close, its finding to go, or a time (a Go duration, also the most a wait
// for the finding lasts).
type WaitFor struct {
	PullRequest *plan.PullRequest `json:"pull_request,omitempty"`
	Gone        bool              `json:"gone,omitempty"`
	After       string            `json:"after,omitempty"`
}

// workSettings are the settings of town.yaml that steer a Work, as they were when it started:
// recorded in its first step, so a replay after pw config set takes the same path. Autonomy is
// only what a Work started before earned levels recorded (the town-wide switch is gone): it
// replays its old path (works.levels false).
type workSettings struct {
	Autonomy        string
	MaxRounds       int
	WorkUSD         float64
	QuestionTimeout time.Duration
	OnTimeout       string
}

// workStart is what the Work's first step reads: its readable id, the brief, the plan a watch's
// respond: or a job's goal gives, the settings, and the playbook it runs on with its level then.
type workStart struct {
	Short    string
	Brief    plan.Brief
	Plan     *plan.Doc
	Settings workSettings
	Level    client.Level
	Weak     string // the playbook matched weakly: it lends its text, never its level or a report
}

// StartWork starts a Work unless one of its key is live, and returns its workflow id and whether
// it started it; the key is no longer settled. Its id is work_<hash of the town and key>_<n>, n the
// number of its readable id work-<n>, issued here from the town's counter, which upkeep never
// prunes: two starts of one finding are one workflow to DBOS, a finding that comes back after its
// Work ended starts a new one, no id repeats, and the id is safe in a URL path and a folder name.
// It writes the row first: the key is unique, so a live Work keeps it.
// Inside a workflow it runs in a step (its starts are not children: a Work outlives what
// started it, and its runs are its own children).
func (c *Core) StartWork(ctx context.Context, in WorkIn) (string, bool, error) {
	var id string
	var started bool
	err := pgx.BeginFunc(ctx, c.Pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `select pg_advisory_xact_lock(hashtext('work:' || $1))`, in.Key); err != nil {
			return err
		}
		if tx.QueryRow(ctx, `select id from town.work where key = $1`, in.Key).Scan(&id) == nil {
			return nil // live: started again below, which DBOS dedups (a start cut off after the row is finished here)
		}
		var short string // issued for the key, then given the id: the row's trigger then issues none
		if err := tx.QueryRow(ctx, `select town.issue('work', $1)`, in.Key).Scan(&short); err != nil {
			return err
		}
		sum := sha256.Sum256([]byte(c.Town.ID + "\n" + in.Key)) // the town too: knowledge lines are keyed by the id, and outlive a town
		id, started = fmt.Sprintf("work_%x_%s", sum[:6], strings.TrimPrefix(short, "work-")), true
		if _, err := tx.Exec(ctx, `update town.enums set ref = $1 where set = 'id' and value = $2`, id, short); err != nil {
			return err
		}
		back, err := c.cameBack(ctx, tx, id, &in)
		if err != nil {
			return err
		}
		nodes := in.Nodes
		if nodes == nil {
			nodes = []string{}
		}
		theme := cmp.Or(in.Watch, in.Job, SourceAsk)
		if _, err := tx.Exec(ctx, `delete from town.settled where key = $1`, in.Key); err != nil {
			return err
		}
		_, err = tx.Exec(ctx, `insert into town.work (id, key, title, theme, source, watch, state, nodes)
			values ($1, $2, $3, $4, $5, nullif($6, ''), jsonb_strip_nulls(jsonb_build_object('phase', $7::text, 'goal', $8::text, 'came_back', nullif($10, ''),
				'citizen', case when $11 then 'yes' end)), $9)`,
			id, in.Key, runes.Cut(in.Title, 120, ""), theme, in.Source, in.Watch, PhaseStarting, runes.Cut(in.Goal, 4000, ""), nodes, back, in.Citizen)
		return err
	})
	if err != nil {
		return "", false, err
	}
	wf, name := c.work, WfWork
	if in.Citizen {
		wf, name = c.citizen, WfCitizen
	}
	_, err = dbos.RunWorkflow(c.F.Ctx, wf, in, dbos.WithWorkflowID(id), dbos.WithQueue(c.F.Queues[QueueCore]),
		dbos.WithWorkflowAttributes(attrs(name, id, map[string]any{"source": in.Source, "watch": in.Watch})))
	return id, started, err
}

// works is one run of the Work workflow; it lives only as long as the call (all state is replayed).
type works struct {
	run
	in      WorkIn
	short   string // work-<n>
	brief   plan.Brief
	set     workSettings
	levels  bool   // past the patch "levels": no gate, no question before a round (docs/design/levels.md)
	follows bool   // past the patch "follow": the answer is followed to its end (docs/design/following-through.md)
	closed  string // how the answer's ask ended, for WorkOut.Closed
	doc     *plan.Doc
	weak    string // startWork's Weak
	round   int
	results map[string]any
	status  map[string]string
	fails   map[string]string
	attempt map[string]int
	cont    map[string]string    // a parked step's next prompt: the question and the reply
	prompts map[string]string    // each agent step's first prompt
	parks   map[string]plan.Park // parked steps: their worker's question waits for the Mayor
	ks      map[string]int       // continuations run of each step
	killed  map[string]int       // runs of each step the kill switch cancelled: not an attempt
	said    []string             // what the overseer said to the Work (pw again's words, then pw say)
	heard   int                  // said messages read
	turns   int
	qa      []plan.Exchange
	note    string
	news    News // the last news of its finding
	waits   int  // waits opened: names their steps
	wakes   int  // a citizen's wakes (docs/design/citizens.md)
}

func (c *Core) work(ctx dbos.Context, in WorkIn) (WorkOut, error) {
	w, _, err := c.begin(ctx, in, WfWork)
	if err != nil {
		return WorkOut{}, err
	}
	return w.live()
}

// begin is the first step of a Work, planned or citizen: its knowledge, its playbook and level, its
// settings and the ledger's first line.
func (c *Core) begin(ctx dbos.Context, in WorkIn, wf string) (*works, workStart, error) {
	var st workStart
	id, err := dbos.GetWorkflowID(ctx)
	if err != nil {
		return nil, st, err
	}
	w := &works{run: run{c: c, ctx: ctx, wf: wf, work: id, watch: in.Watch}, in: in, results: map[string]any{}, status: map[string]string{},
		fails: map[string]string{}, attempt: map[string]int{}, cont: map[string]string{}, prompts: map[string]string{},
		parks: map[string]plan.Park{}, ks: map[string]int{}, killed: map[string]int{}}
	w.run.hold = w.hold
	if err := w.unit(Unit{Name: UnitKnow}, func(rec *Rec) error {
		var err error
		st, err = dbos.RunAsStep(ctx, func(sctx context.Context) (workStart, error) { return c.startWork(sctx, id, in) }, dbos.WithStepName("start"))
		rec.Labels["know"], rec.Measures["nodes"] = "load", float64(len(st.Brief.Nodes))
		rec.Labels["playbook"] = map[bool]string{true: "yes", false: "no"}[st.Brief.Playbook != ""]
		rec.Labels["level"] = st.Level.Level
		return err
	}); err != nil {
		return nil, st, err
	}
	w.short, w.brief, w.set, w.doc, w.weak = st.Short, st.Brief, st.Settings, st.Plan, st.Weak
	if in.Again != nil {
		w.said = []string{in.Again.Words}
		w.brief.Said = w.said
	}
	return w, st, nil
}

// startWork is the Work's first step: its knowledge (the nodes it concerns and their describe text,
// the playbook that matches its goal), the plan its watch's respond: or its job gives, and the
// settings it keeps.
func (c *Core) startWork(ctx context.Context, id string, in WorkIn) (workStart, error) {
	st := workStart{Settings: workSettings{MaxRounds: c.Town.Limits.MaxRounds, WorkUSD: c.Town.Limits.WorkUSD,
		QuestionTimeout: c.Town.HITL.QuestionTimeout.D(), OnTimeout: c.Town.HITL.OnQuestionTimeout}}
	if err := c.Pool.QueryRow(ctx, `select coalesce(town.id_of('work', $1), '')`, id).Scan(&st.Short); err != nil {
		return st, err
	}
	if err := LoadPlaybooks(ctx, c.Pool, c.Town); err != nil {
		return st, err
	}
	pb, book, help, err := c.bestPlaybook(ctx, in.Goal, in.Watch)
	if err != nil {
		return st, err
	}
	if st.Level, err = Standing(ctx, c.Pool, c.Town, map[bool]string{true: book.ID}[help == ""], book.Version); err != nil {
		return st, err
	}
	st.Level.Why, st.Weak = cmp.Or(help, st.Level.Why), map[bool]string{true: book.ID}[help != ""]
	nodes := in.Nodes
	if in.Again != nil && in.Again.Node != "" { // the Work sent back is read first
		nodes = append([]string{in.Again.Node}, nodes...)
	}
	k, err := c.knownNodes(ctx, in.Goal, nodes)
	if err != nil {
		return st, err
	}
	st.Brief = plan.Brief{Work: st.Short, Key: in.Key, Title: in.Title, Goal: in.Goal, Nodes: k.Nodes, Known: k.Text, Playbook: pb,
		Finding: in.Finding, Town: plan.TownOffer(c.Town), Level: st.Level.Level + ": " + st.Level.Why}
	s := plan.Subject{Source: map[string]string{SourceWatch: "event"}[in.Source], Watch: in.Watch, Nodes: k.Nodes, Goal: in.Goal, Finding: in.Finding}
	var body string
	switch {
	case in.Job != "" && c.Pool.QueryRow(ctx, `select body from town.defs where kind = 'job' and name = $1 and state in ('active','paused')`, in.Job).Scan(&body) == nil:
		if j, err := town.ParseJob(body, nil); err == nil {
			s.Respond, s.Role = in.Goal, j.Role // the job's goal is its one step, worked as its role
		}
	case in.Watch != "" && c.Pool.QueryRow(ctx, `select body from town.defs where kind = 'watch' and name = $1 and state = 'active'`, in.Watch).Scan(&body) == nil:
		if spec, err := watch.Parse(body); err == nil {
			s.Respond, s.Role, s.Uses = spec.Respond, spec.Role, c.watchConnections(*spec)
		}
	}
	switch {
	case in.Quiet || in.Again != nil: // sent back: the Mayor plans it
	case pb != "" && st.Level.Reviewed && len(book.Steps) == 1: // a known job: its one step at once, no planning turn
		st.Plan = plan.Known(s, book.ID, pb, book.Steps[0], c.Town)
	case pb == "":
		st.Plan, _ = plan.Route(s, c.Town)
	}
	ran, _ := json.Marshal(map[string]any{"playbook": map[bool]any{true: book, false: map[string]any{"help": book, "why": help}}[help == ""]})
	if book.ID == "" {
		ran = []byte(`{}`)
	}
	if _, err = c.Pool.Exec(ctx, `update town.work set nodes = $2, state = state || $3 where id = $1`, id, k.Nodes, ran); err != nil {
		return st, err
	}
	// the ledger starts with the Work: in this step, so no step is added to any Work's sequence
	book.Version = cmp.Or(book.Version, "-")
	ns := []note{{key: "started", text: fmt.Sprintf("started from %s %s: %s. Playbook %s (version %s), level %s",
		in.Source, in.Key, runes.Cut(in.Goal, 300, "…"), cmp.Or(book.ID, "none"), book.Version, st.Level.Level+map[bool]string{true: ": " + help}[help != ""])}}
	var first []string
	for _, n := range k.Nodes {
		if strings.HasPrefix(n, "work/") {
			first = append(first, n)
		}
	}
	if len(first) > 0 {
		ns = append(ns, note{key: "read-first", text: "read first: " + strings.Join(first, ", ")})
	}
	return st, c.ledger(ctx, id, st.Short, ns...)
}

// PatchFollow is false only in a test that records a Work as the code before the patch "follow"
// did, to prove such a Work replays its old path after an upgrade.
var PatchFollow = true

// live is the Work from its plan to its end. Past the patch "levels" a watch's finding starts at
// once (its playbook's level, or look, holds what it may change); before it, a finding no
// responder worked on asked the overseer first, and a Work recorded before the patch replays that.
func (w *works) live() (WorkOut, error) {
	var err error
	if w.levels, err = dbos.Patch(w.ctx, "levels"); err != nil {
		return WorkOut{}, err
	}
	if PatchFollow {
		if w.follows, err = dbos.Patch(w.ctx, "follow"); err != nil {
			return WorkOut{}, err
		}
	}
	if w.doc == nil {
		if end, out, err := w.quiet(); end {
			return out, err
		}
	}
	if w.doc == nil {
		if w.doc, err = w.mayorPlan(); err != nil || w.doc == nil {
			return w.end("stopped", cmp.Or(w.halt, "no-plan"), "", err)
		}
	}
	if err := w.savePlan(); err != nil {
		return WorkOut{}, err
	}
	limit := w.set.MaxRounds
	for round := 0; ; {
		if gone, err := w.goneNow(); err != nil || gone {
			return w.end("unanswered", "gone", "", err)
		}
		if stopped, err := w.runSteps(); err != nil || stopped != "" {
			return w.end("stopped", stopped, "", err)
		}
		if w.doc.Finished(w.results, w.status) {
			out, again, err := w.answer(w.ruleAnswer(), "none", "rule", nil)
			if !again {
				return out, err
			}
		}
		if why := w.outOfRounds(round, limit); why != "" {
			r, timedOut, err := w.ask("limit", map[string]string{"out-of-rounds": "This Work used its judge rounds without an answer.",
				"spend-limit": "This Work reached limits.work_usd without an answer."}[why]+" Reply more to give it more rounds, or stop.",
				[]string{"more", "stop"}, w.set.QuestionTimeout)
			if err != nil || timedOut || r.Text != "more" {
				return w.end("unanswered", cmp.Or(map[bool]string{true: "gone"}[r.From == FromNews], why), "", err)
			}
			limit = round + w.set.MaxRounds
		}
		if gone, err := w.goneNow(); err != nil || gone { // what came while the steps ran, before the judge reads it
			return w.end("unanswered", "gone", "", err)
		}
		round++
		w.round = round
		w.setState(PhaseJudging, map[string]any{"round": round})
		t, err := w.mayorTurn(plan.JudgePrompt(w.brief, w.doc, w.results, w.status, w.fails, w.qa, w.note, w.parks), round)
		if err != nil || w.halt != "" {
			return w.end("stopped", w.halt, "", err)
		}
		w.note = ""
		askedFor := false
		if t != nil && t.Verdict != "answer" {
			var gone bool
			if askedFor, gone, err = w.answerParked(t); err != nil || gone {
				return w.end("unanswered", "gone", "", err)
			}
		}
		switch {
		case t == nil:
			w.note = "the last judge turn failed; judge again"
		case t.Verdict == "answer":
			out, again, err := w.answer(t.Answer, t.Action, "judge", t.Learn)
			if !again {
				return out, err
			}
			limit = round + w.set.MaxRounds
		case t.Verdict == "more" && len(t.Steps) == 0: // only replies to parked workers
		case t.Verdict == "ask" && askedFor: // the parked worker's question went to the overseer
		case t.Verdict == "later":
			after, _ := plan.LaterAfter(t.After) // checked with the turn (plan.CheckTurn)
			w.setState(PhaseLater, map[string]any{"later": time.Duration(after).String()})
			if _, err := dbos.Sleep(w.ctx, after); err != nil {
				return WorkOut{}, err
			}
			w.note = "you asked to look again later; it is later now: judge again, and run steps if you need fresh facts"
		case t.Verdict == "more":
			if err := w.more(t, round); err != nil {
				return WorkOut{}, err
			}
			if w.doc == nil {
				return w.end("stopped", "no-plan", "", nil)
			}
		case t.Verdict == "ask":
			r, timedOut, err := w.ask("question", t.Question+"\n\nWhy: "+t.Why, nil, w.set.QuestionTimeout)
			if err != nil {
				return WorkOut{}, err
			}
			if r.From == FromNews {
				return w.end("unanswered", "gone", "", nil)
			}
			if timedOut {
				if w.set.OnTimeout == "fail" {
					return w.end("unanswered", "no-reply", "", nil)
				}
				r.Text = "No reply came in time. Go on with your best assumption and say so in the answer."
			}
			w.qa = append(w.qa, plan.Exchange{Question: t.Question, Reply: r.Text})
		}
	}
}

// quiet asks the overseer about a finding the watch said needs no worker (before the patch
// "levels", any finding no responder worked on): they pick it up or let it go. True when the Work
// ended there.
func (w *works) quiet() (bool, WorkOut, error) {
	if w.in.Source != SourceWatch || w.in.Again != nil || w.levels && !w.in.Quiet {
		return false, WorkOut{}, nil
	}
	q := cmp.Or(w.in.Notify, w.in.Title) + "\n\nReply investigate for the town to look into it, or done."
	r, timedOut, err := w.ask("finding", q, []string{"investigate", "done"}, 30*24*time.Hour)
	if err != nil || r.From == FromNews || timedOut || r.Text != "investigate" {
		out, err := w.end("unanswered", cmp.Or(map[bool]string{true: "gone"}[r.From == FromNews], map[bool]string{true: "no-reply"}[timedOut], "done"), "", err)
		return true, out, err
	}
	return false, WorkOut{}, nil
}

// more adds a judge's next steps; limits.max_rounds and limits.work_usd bound them. A Work
// recorded before the patch "levels" with autonomy extension asked the overseer first (yes, stop,
// or other steps in YAML), and replays that. A nil plan afterwards stops the Work.
func (w *works) more(t *plan.Turn, round int) error {
	steps := t.Steps
	if len(steps) == 0 {
		return nil
	}
	if !w.levels && w.set.Autonomy != "autonomous" {
		body, _ := yaml.Marshal(map[string]any{"steps": t.Steps})
		r, timedOut, err := w.ask("more", "The Mayor wants another round: "+t.Why+"\n\n"+string(body)+
			"\nReply yes to run it, stop, or the steps to run instead (YAML, as above).", nil, 7*24*time.Hour)
		if err != nil {
			return err
		}
		switch text := strings.TrimSpace(r.Text); {
		case timedOut || r.From == FromNews || strings.EqualFold(text, "stop"):
			w.doc = nil
			return nil
		case !strings.EqualFold(text, "yes"):
			var d plan.Doc
			if yaml.Unmarshal([]byte(text), &d) != nil || len(d.Steps) == 0 {
				w.note = "the overseer did not run your steps and replied: " + runes.Cut(text, 500, "…")
				return nil
			}
			steps = d.Steps
		}
	}
	added, err := w.check(fmt.Sprintf("steps-check:%d", round), func() (*plan.Doc, error) {
		d := *w.doc
		d.Steps = slices.Clone(w.doc.Steps)
		return &d, d.Add(slices.Clone(steps), w.c.Town)
	})
	if err != nil {
		return err
	}
	if added.Err != "" {
		w.note = "your steps were refused: " + added.Err
		return nil
	}
	w.doc = added.Doc
	return w.savePlan()
}

// outOfRounds says why a Work may not judge again: its rounds or its spend are used up.
func (w *works) outOfRounds(round, limit int) string {
	if round >= limit {
		return "out-of-rounds"
	}
	spent, err := dbos.RunAsStep(w.ctx, func(ctx context.Context) (float64, error) {
		var usd float64
		err := w.c.Pool.QueryRow(ctx, `select `+Spent(`work = $1`), w.work).Scan(&usd)
		return usd, err
	}, dbos.WithStepName(fmt.Sprintf("spent:%d", round)))
	if err == nil {
		w.setState("", map[string]any{"spent": spent})
	} else if unread, perr := dbos.Patch(w.ctx, "spend-unread"); perr != nil || unread {
		return "spend-limit" // a spend that cannot be read is at the limit; a Work recorded before went on
	}
	if err == nil && spent >= w.set.WorkUSD {
		return "spend-limit"
	}
	return ""
}

func (w *works) ruleAnswer() string {
	var parts []string
	for _, s := range w.doc.Steps {
		if res, ok := w.results[s.ID].(map[string]any); ok && w.status[s.ID] == plan.Finished {
			if f, _ := res["finding"].(string); f != "" {
				parts = append(parts, s.ID+": "+f)
			}
		}
	}
	return runes.Cut(strings.Join(parts, "\n"), 4000, "")
}

// DoneTimeout is how long an answer that asks the overseer to act (approval, direction) waits for
// done or again. Silence is not done: past it the Work ends unanswered.
var DoneTimeout = 30 * 24 * time.Hour

// answer ends the Work with its answer. Past the patch "follow" the Work first follows what it
// proposed or changed (follow): a pull request to its merge, then the proof, and ends verified
// only on that. A Work recorded before it asks the overseer to say done, as it did, except that
// silence now ends it unanswered. Either way the overseer may send it back (again, pw again):
// then it returns true and the Work works another round, with what they said and without its done
// rule. How it closed is the record's closed label (docs/design/levels.md).
func (w *works) answer(text, action, by string, learn *plan.Learn) (WorkOut, bool, error) {
	more := map[string]any{"answer": runes.Cut(text, 4000, ""), "by": by}
	if learn != nil && learn.Fit != nil && !*learn.Fit { // it counts neither way for a playbook that did not fit it
		more["unfit"] = map[string]string{"id": learn.ID, "why": "playbook " + learn.ID + " did not fit this Work, the Mayor judged: its level is not used and the Work counts neither way for it"}
	}
	w.mark("", more, note{key: "answer:" + hashOf(text), text: "answered (by " + by + "): " + text})
	outcome := "answered"
	if w.follows {
		closed, verified, again, err := w.follow(text, action)
		if err != nil || again || w.halt != "" {
			if err == nil && w.halt != "" {
				out, err := w.end("stopped", w.halt, "", nil)
				return out, false, err
			}
			return WorkOut{}, again, err
		}
		w.closed = closed
		outcome = map[bool]string{true: "verified", false: outcome}[verified]
	} else if action != "" && action != "none" {
		r, timedOut, err := w.ask("done", text+"\n\nReply done when it is done, or again with what is wrong (pw again).", []string{"done", "again"}, DoneTimeout)
		if err != nil {
			return WorkOut{}, false, err
		}
		switch {
		case timedOut:
			w.closed = "no-reply"
		case r.From == FromOverseer && r.Text == "done":
			w.closed = "done"
		case r.From == FromNews:
			w.closed = "gone"
		}
		if r.From == FromOverseer && r.Text == "again" {
			return WorkOut{}, true, w.sentBack(text)
		}
	}
	if w.closed == "no-reply" {
		outcome = "unanswered"
	}
	reason := map[bool]string{true: "gone"}[w.news.State == NewsGone]
	if outcome == "unanswered" {
		reason = "no-reply"
	}
	if learn != nil && learn.ID == w.weak && (learn.Fit == nil || !*learn.Fit || w.doc == nil || !slices.ContainsFunc(w.doc.Steps, func(s plan.Step) bool { return s.Playbook == w.weak && w.status[s.ID] == plan.Finished })) {
		learn = nil // a weak match is written to only when it fit and its steps were the ones run
	}
	if learn != nil && learn.None == "" {
		if err := w.unit(Unit{Name: UnitLearn}, func(rec *Rec) error {
			_, err := dbos.RunAsStep(w.ctx, func(ctx context.Context) (bool, error) {
				return true, w.c.learn(ctx, w.work, w.short, w.brief.Nodes, learn)
			}, dbos.WithStepName("playbook"))
			return err
		}); err != nil {
			return WorkOut{}, false, err
		}
	}
	out, err := w.end(outcome, reason, text, nil)
	return out, false, err
}

// goneNow reads the Work's news and says whether its finding going ends it now. Past the patch
// "follow" a Work that changed something goes on: the judge looks at it, and the finding gone is
// then its proof.
func (w *works) goneNow() (bool, error) {
	gone, err := w.readNews()
	if err != nil || !gone || !w.follows {
		return gone, err
	}
	w.units++
	ch, err := dbos.RunAsStep(w.ctx, func(ctx context.Context) (bool, error) {
		var ok bool
		return ok, w.c.Pool.QueryRow(ctx, `select exists (`+changed+`)`, w.work).Scan(&ok)
	}, dbos.WithStepName(fmt.Sprintf("changed:%d", w.units)))
	return !ch, err
}

// end finishes the Work: what it learned into its knowledge node, a record of how it ended, its
// row deleted.
func (w *works) end(outcome, reason, answer string, err error) (WorkOut, error) {
	if err != nil {
		return WorkOut{}, err
	}
	out := WorkOut{Outcome: outcome, Reason: reason, Closed: w.closed}
	err = w.unit(Unit{Name: UnitAnswer}, func(rec *Rec) error {
		rec.Labels["outcome"], rec.Labels["reason"], rec.Labels["by"] = outcome, reason, w.in.Source
		rec.Measures["round"], rec.Measures["turns"] = float64(w.round), float64(w.turns)
		if w.wakes > 0 {
			rec.Measures["wakes"] = float64(w.wakes)
		}
		_, err := dbos.RunAsStep(w.ctx, func(ctx context.Context) (bool, error) {
			return true, w.c.finish(ctx, w.work, w.short, w.in, w.brief.Nodes, out, answer, w.round)
		}, dbos.WithStepName("finish"))
		return err
	})
	return out, err
}

// setState merges into the Work's state what a person reads (phase "" keeps the phase), as a step.
func (w *works) setState(phase string, more map[string]any) { w.mark(phase, more, note{}) }

// mark is setState with a line for the Work's ledger, written in the same step: a milestone adds
// no step to the Work's sequence. A line that cannot be written does not stop the Work; the end
// is written again by finish.
func (w *works) mark(phase string, more map[string]any, n note) {
	if more == nil {
		more = map[string]any{}
	}
	if phase != "" {
		more["phase"] = phase
	}
	b, _ := json.Marshal(more)
	w.units++ // names the step; the unit counter is the workflow's own
	dbos.RunAsStep(w.ctx, func(ctx context.Context) (bool, error) {
		// unfit: the Mayor judged the Work's playbook did not fit it; from then on it is help only
		_, err := w.c.Pool.Exec(ctx, `update town.work set state = (state || $2) - 'unfit' || case when state->'playbook'->>'id' = $2#>>'{unfit,id}'
			then jsonb_build_object('playbook', jsonb_build_object('help', state->'playbook', 'why', $2#>>'{unfit,why}')) else '{}' end where id = $1`, w.work, b)
		if err == nil && n.key != "" {
			if lerr := w.c.ledger(ctx, w.work, w.short, n); lerr != nil && w.c.F != nil {
				w.c.F.Log.Warn("ledger", "work", w.short, "err", lerr)
			}
		}
		return true, err
	}, dbos.WithStepName(fmt.Sprintf("state:%d", w.units)))
}

// ask is WaitForPerson for the Work, as the unit ask, labelled with what kind of question it is:
// its phase is waiting meanwhile, and its finding's news may end the wait (FromNews) when the
// finding is gone.
func (w *works) ask(kind, question string, options []string, timeout time.Duration) (Reply, bool, error) {
	return w.wait(kind, Ask{Question: question, Options: options, Timeout: timeout, News: w.readNews})
}

// wait is ask for any Ask: a following Work's merge and stuck items check their event on a timer.
func (w *works) wait(kind string, a Ask) (Reply, bool, error) {
	var r Reply
	var timedOut bool
	n := w.waits + 1
	a.Kind = kind
	w.mark(PhaseWaiting, nil, note{key: fmt.Sprintf("wait:%d", n), text: "waiting (" + kind + "): " + runes.Cut(firstLine(a.Question), 300, "…")})
	err := w.unit(Unit{Name: UnitAsk}, func(rec *Rec) error {
		var err error
		w.waits++
		r, timedOut, err = WaitForPerson(w.ctx, w.c, a)
		rec.Labels["outcome"] = map[bool]string{true: "timed-out", false: cmp.Or(map[bool]string{true: "gone"}[r.From == FromNews], "replied")}[timedOut]
		rec.Labels["ask"] = kind
		return err
	})
	how := map[bool]string{true: "no reply in time", false: map[bool]string{true: "the finding went", false: "replied " + runes.Cut(firstLine(r.Text), 200, "…")}[r.From == FromNews]}[timedOut]
	w.mark(PhaseRunning, nil, note{key: fmt.Sprintf("waited:%d", n), text: "the " + kind + " wait closed: " + how})
	return r, timedOut, err
}

// readNews takes the news sent to the Work: what its watch saw of its finding, kept on its state
// (true when the finding is gone), and what the overseer said, which the Mayor reads from its next
// turn on (the state's heard counts what the Work has read of said).
func (w *works) readNews() (bool, error) {
	ns, err := readNews(w.ctx)
	if err != nil || len(ns) == 0 {
		return false, err
	}
	return w.takeNews(ns)
}

// takeNews is readNews for messages already received.
func (w *works) takeNews(ns []News) (bool, error) {
	var finding []News
	for _, n := range ns {
		if n.State == NewsSaid {
			w.said = append(w.said, n.Summary)
		} else {
			finding = append(finding, n)
		}
	}
	if len(finding) < len(ns) {
		w.heard += len(ns) - len(finding)
		w.brief.Said = w.said
		w.setState("", map[string]any{"heard": w.heard})
	}
	if ns = finding; len(ns) == 0 {
		return false, nil
	}
	seen := 0
	if v, ok := w.state("news"); ok {
		var old struct{ Seen int }
		json.Unmarshal(v, &old)
		seen = old.Seen
	}
	for _, n := range ns {
		w.news = n
		if n.State == NewsStill {
			seen++
		}
	}
	w.setState("", map[string]any{"news": map[string]any{"seen": seen, "state": w.news.State, "summary": w.news.Summary, "run": w.news.Run}})
	return w.news.State == NewsGone, nil
}

// state reads one key of the Work's state, as a step.
func (w *works) state(key string) (json.RawMessage, bool) {
	w.units++
	v, err := dbos.RunAsStep(w.ctx, func(ctx context.Context) (json.RawMessage, error) {
		var v json.RawMessage
		err := w.c.Pool.QueryRow(ctx, `select coalesce(state->$2, 'null') from town.work where id = $1`, w.work, key).Scan(&v)
		return v, err
	}, dbos.WithStepName(fmt.Sprintf("state:%d", w.units)))
	return v, err == nil && string(v) != "null"
}

// savePlan keeps the plan on the Work's state, every agent step named first.
func (w *works) savePlan() error {
	for i := range w.doc.Steps {
		if s := &w.doc.Steps[i]; s.Do == plan.DoAgent && s.Name == "" {
			s.Name = w.name(s.ID, s.Prompt, s.Uses)
		}
	}
	var names []string
	for _, st := range w.doc.Steps {
		names = append(names, cmp.Or(st.Name, st.ID))
	}
	text := "planned: " + strings.Join(names, ", ")
	w.mark(PhaseRunning, map[string]any{"plan": w.doc}, note{key: "plan:" + hashOf(text), text: text})
	return nil
}

// StopWork cancels a Work and the runs it has going (pw end, pw clear), takes its waits out of the
// cache, and ends it: a record of kind work (stopped), its row deleted. Its ledger keeps what it
// found so far and gets its last line.
func (c *Core) StopWork(ctx context.Context, id string) error {
	var in WorkIn
	var short string
	if err := c.Pool.QueryRow(ctx, `select key, source, coalesce(watch, ''), coalesce(town.id_of('work', id), '') from town.work where id = $1`,
		id).Scan(&in.Key, &in.Source, &in.Watch, &short); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrNoWorkflow
		}
		return err
	}
	if err := dbos.CancelWorkflow(c.F.Ctx, id, dbos.WithCancelChildren()); err != nil {
		return err
	}
	c.Waits.drop(id)
	return c.finish(ctx, id, short, in, nil, WorkOut{Outcome: "stopped", Reason: "cancelled"}, "", 0)
}

// finish is a Work's end in the database: the last line of its ledger and its answer onto the
// nodes it concerns, then in one transaction its record, the row's delete and, for a watch's
// finding that is still there and was answered (or let go), its settled row.
func (c *Core) finish(ctx context.Context, id, short string, in WorkIn, nodes []string, out WorkOut, answer string, rounds int) error {
	if err := c.ended(ctx, id, short, in, nodes, out, answer); err != nil {
		return err
	}
	err := pgx.BeginFunc(ctx, c.Pool, func(tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, `insert into town.record (kind, name, work, labels, measures)
			select $1, $2, $3, jsonb_strip_nulls(jsonb_build_object('outcome', $4::text, 'reason', nullif($5, ''), 'source', $6::text,
				'watch', nullif($7, ''), 'playbook', w.state->'playbook'->>'id', 'version', w.state->'playbook'->>'version',
				'closed', nullif($9, ''), 'match', coalesce(w.state->'playbook'->>'score', w.state#>>'{playbook,help,score}'), 'help', w.state->'playbook'->>'why', 'pull_request', w.state->'follow'->>'pull_request',
				'came_back', w.state->>'came_back', 'citizen', w.state->>'citizen', 'hash', nullif($10, ''), 'level', (select u.labels->>'level'
				from town.record u where u.kind = 'unit' and u.work = w.id and u.labels ? 'level' order by u.id limit 1), 'changed', case when exists (`+strings.Replace(changed, "$1", "w.id", 1)+`) then 'yes' end)),
				jsonb_build_object('rounds', $8::int, 'cost_usd', `+Spent(`work = $3`)+`, 'asks', (select count(*) from town.record a
					where a.kind = 'unit' and a.name = 'ask' and a.work = $3))
			from town.work w where w.id = $3`, RecordWork, in.Key, id, out.Outcome, out.Reason, in.Source, in.Watch, rounds, out.Closed, in.Hash)
		if err != nil || tag.RowsAffected() == 0 {
			return err // ended already (pw end)
		}
		if in.Source == SourceWatch && in.Hash != "" && !strings.HasSuffix(in.Key, "/flood") && out.Reason != "gone" && out.Closed != "gone" &&
			(out.Outcome == "answered" || out.Outcome == "unanswered" && out.Reason == "done") {
			// A Work that carried a change follows it instead, unless its pull request closed unmerged.
			if _, err := tx.Exec(ctx, `insert into town.settled (key, watch, hash, work, answer) select $1, $2, $3, $4, $5
				where $6 = 'unmerged' or not exists (`+strings.Replace(changed, "$1", "$4", 1)+`)
				on conflict (key) do update set watch = $2, hash = $3, work = $4, answer = $5, at = now(), seen_at = now(), seen = 0`,
				in.Key, in.Watch, in.Hash, id, runes.Cut(cmp.Or(answer, "let go: "+out.Reason), 2000, "…"), out.Closed); err != nil {
				return err
			}
		}
		_, err = tx.Exec(ctx, `delete from town.work where id = $1`, id)
		return err
	})
	return err
}

// hold is what a Work does when the gate halts it. While the town is stopped (pw stop) it waits for
// pw start and checks again. At a day's spend limit it asks the overseer more | stop: more lets it
// go on for the rest of the day (UTC), stop keeps the halt and the Work ends.
func (w *works) hold(why string) (bool, error) {
	if why == HaltKill {
		w.setState(PhaseHeld, nil)
		err := awaitStart(w.ctx)
		w.setState(PhaseRunning, nil)
		return true, err
	}
	r, timedOut, err := w.ask("spend", "Today's spend reached its day limit (limits.town_day_usd, or limits.watch_day_usd for this watch). "+
		"Reply more to let this Work go on today, or stop.", []string{"more", "stop"}, w.set.QuestionTimeout)
	if err != nil || timedOut || r.Text != "more" {
		return false, err
	}
	w.over, err = dbos.RunAsStep(w.ctx, func(context.Context) (string, error) { return time.Now().UTC().Format(time.DateOnly), nil },
		dbos.WithStepName(fmt.Sprintf("over:%d", w.waits)))
	return true, err
}

// Errors of Say and Again.
var (
	ErrNotLive = errors.New("no live Work of that id")
	ErrBusy    = errors.New("the Work is working: say it with pw say")
)

// Say gives a live Work the overseer's words (pw say): kept on its state (said) for a person
// to read, and sent to it as news, which it reads before its next round and while it waits; the
// Mayor reads them from its next turn on.
func (c *Core) Say(ctx context.Context, id, words string) error {
	tag, err := c.Pool.Exec(ctx, `update town.work set state = jsonb_set(state, '{said}', coalesce(state->'said', '[]') ||
		jsonb_build_array(jsonb_build_object('text', $2::text, 'at', now()))) where id = $1`, id, runes.Cut(words, 2000, ""))
	if err != nil || tag.RowsAffected() == 0 {
		return cmp.Or(err, ErrNotLive)
	}
	return SendNews(c.F.Ctx, id, News{State: NewsSaid, Summary: runes.Cut(words, 2000, "")})
}

// Again sends a Work back with what was wrong (pw again) and returns the Work that works on
// it. A live Work waiting on done (its answer asked the overseer to act) gets the words and the
// reply again, and works another round; another live Work is busy (ErrBusy). A finished one starts
// a new Work on its key, whose Mayor reads the finished Work's knowledge node
// and the words first; ErrBusy when a Work of the key is live already.
func (c *Core) Again(ctx context.Context, id, words string) (string, error) {
	var live bool
	if err := c.Pool.QueryRow(ctx, `select exists (select 1 from town.work where id = $1)`, id).Scan(&live); err != nil {
		return "", err
	}
	if live {
		for _, wt := range c.Waits.Of(id) {
			if slices.Contains(wt.Options, "again") {
				if err := c.Say(ctx, id, words); err != nil {
					return "", err
				}
				_, err := c.Reply(wt.Item, "again")
				return id, err
			}
		}
		return id, ErrBusy
	}
	var in WorkIn
	var short string
	err := c.Pool.QueryRow(ctx, `select r.name, r.labels->>'source', coalesce(r.labels->>'watch', ''), coalesce(town.id_of('work', $1), '')
		from town.record r where r.kind = $2 and r.work = $1`, id, RecordWork).Scan(&in.Key, &in.Source, &in.Watch, &short)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", ErrNoWorkflow
	} else if err != nil {
		return "", err
	}
	if ws, err := dbos.ListWorkflows(c.F.Ctx, dbos.WithFilterWorkflowIDs(id)); err == nil && len(ws) == 1 { // what it was started with, while DBOS keeps it
		b, _ := json.Marshal(ws[0].Input)
		if s, ok := ws[0].Input.(string); ok {
			b = []byte(s)
		}
		json.Unmarshal(b, &in)
	}
	node, _ := WorkNode(ctx, c.Pool, id, short)
	if in.Title == "" { // pruned: the knowledge node's title is what is left
		c.Pool.QueryRow(ctx, `select title from knowledge.nodes where id = $1`, node).Scan(&in.Title)
	}
	in.Title, in.Goal = cmp.Or(in.Title, in.Key), cmp.Or(in.Goal, in.Title, in.Key)
	in.Quiet, in.Again = false, &Again{Of: cmp.Or(short, id), Node: node, Words: runes.Cut(words, 2000, "")}
	again, started, err := c.StartWork(ctx, in)
	if err == nil && !started {
		return again, ErrBusy
	}
	return again, err
}

func firstLine(s string) string { l, _, _ := strings.Cut(strings.TrimSpace(s), "\n"); return l }

func hashOf(s string) string {
	sum := sha256.Sum256([]byte(s))
	return hex.EncodeToString(sum[:4])
}
