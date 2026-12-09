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
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/dbos-inc/dbos-transact-golang/dbos"
	"github.com/jackc/pgx/v5"
	"gopkg.in/yaml.v3"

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
}

// WorkOut is how a Work ended.
type WorkOut struct {
	Outcome string `json:"outcome"` // answered | unanswered | stopped
	Reason  string `json:"reason,omitempty"`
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
	// A parked worker's question (pw question).
	Question string   `json:"question,omitempty"`
	Options  []string `json:"options,omitempty"`
}

// workSettings are the settings of town.yaml that steer a Work, as they were when it started:
// recorded in its first step, so a replay after pw config set takes the same path.
type workSettings struct {
	Autonomy        string
	MaxRounds       int
	WorkUSD         float64
	QuestionTimeout time.Duration
	OnTimeout       string
}

// workStart is what the Work's first step reads: its readable id, the brief, the plan a watch's
// respond: or a job's goal gives, and the settings.
type workStart struct {
	Short    string
	Brief    plan.Brief
	Plan     *plan.Doc
	Settings workSettings
}

// StartWork starts a Work unless one of its key is live, and returns its workflow id and whether
// it started it. Its id is work_<hash of the key>_<n>, n one more than the Works of the key that
// ended, so two starts of one finding are one workflow to DBOS, a finding that comes back after its
// Work ended starts a new one, and the id is safe in a URL path and a folder name. It writes the row first: the key is unique, so a live Work keeps it.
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
		var n int
		if err := tx.QueryRow(ctx, `select count(*) from town.record where kind = $1 and name = $2`, RecordWork, in.Key).Scan(&n); err != nil {
			return err
		}
		sum := sha256.Sum256([]byte(in.Key))
		id, started = fmt.Sprintf("work_%x_%d", sum[:6], n+1), true
		nodes := in.Nodes
		if nodes == nil {
			nodes = []string{}
		}
		theme := cmp.Or(in.Watch, in.Job, SourceAsk)
		_, err := tx.Exec(ctx, `insert into town.work (id, key, title, theme, source, watch, state, nodes) values ($1, $2, $3, $4, $5, nullif($6, ''),
			jsonb_build_object('phase', $7::text, 'goal', $8::text), $9)`, id, in.Key, runes.Cut(in.Title, 120, ""), theme, in.Source, in.Watch,
			PhaseStarting, runes.Cut(in.Goal, 4000, ""), nodes)
		return err
	})
	if err != nil {
		return "", false, err
	}
	_, err = dbos.RunWorkflow(c.F.Ctx, c.work, in, dbos.WithWorkflowID(id), dbos.WithQueue(c.F.Queues[QueueCore]),
		dbos.WithWorkflowAttributes(attrs(WfWork, id, map[string]any{"source": in.Source, "watch": in.Watch})))
	return id, started, err
}

// works is one run of the Work workflow; it lives only as long as the call (all state is replayed).
type works struct {
	run
	in      WorkIn
	short   string // work-<n>
	brief   plan.Brief
	set     workSettings
	doc     *plan.Doc
	round   int
	results map[string]any
	status  map[string]string
	fails   map[string]string
	attempt map[string]int
	cont    map[string]string // a parked step's next prompt: the question and the reply
	prompts map[string]string // each agent step's first prompt
	turns   int
	qa      []plan.Exchange
	note    string
	news    News // the last news of its finding
	waits   int  // waits opened: names their steps
}

func (c *Core) work(ctx dbos.Context, in WorkIn) (WorkOut, error) {
	id, err := dbos.GetWorkflowID(ctx)
	if err != nil {
		return WorkOut{}, err
	}
	w := &works{run: run{c: c, ctx: ctx, wf: WfWork, work: id, watch: in.Watch}, in: in, results: map[string]any{}, status: map[string]string{},
		fails: map[string]string{}, attempt: map[string]int{}, cont: map[string]string{}, prompts: map[string]string{}}
	var st workStart
	if err := w.unit(Unit{Name: UnitKnow}, func(rec *Rec) error {
		var err error
		st, err = dbos.RunAsStep(ctx, func(sctx context.Context) (workStart, error) { return c.startWork(sctx, id, in) }, dbos.WithStepName("start"))
		rec.Labels["know"], rec.Measures["nodes"] = "load", float64(len(st.Brief.Nodes))
		rec.Labels["playbook"] = map[bool]string{true: "yes", false: "no"}[st.Brief.Playbook != ""]
		return err
	}); err != nil {
		return WorkOut{}, err
	}
	w.short, w.brief, w.set, w.doc = st.Short, st.Brief, st.Settings, st.Plan
	return w.live()
}

// startWork is the Work's first step: its knowledge (the nodes it concerns and their describe text,
// the playbook that matches its goal), the plan its watch's respond: or its job gives, and the
// settings it keeps.
func (c *Core) startWork(ctx context.Context, id string, in WorkIn) (workStart, error) {
	st := workStart{Settings: workSettings{Autonomy: c.Town.Autonomy, MaxRounds: c.Town.Limits.MaxRounds, WorkUSD: c.Town.Limits.InvestigationUSD,
		QuestionTimeout: c.Town.HITL.QuestionTimeout.D(), OnTimeout: c.Town.HITL.OnQuestionTimeout}}
	if err := c.Pool.QueryRow(ctx, `select coalesce(town.id_of('work', $1), '')`, id).Scan(&st.Short); err != nil {
		return st, err
	}
	if err := LoadPlaybooks(ctx, c.Pool, c.Town); err != nil {
		return st, err
	}
	pb, err := c.bestPlaybook(ctx, in.Goal)
	if err != nil {
		return st, err
	}
	k, err := c.knownNodes(ctx, in.Goal, in.Nodes)
	if err != nil {
		return st, err
	}
	st.Brief = plan.Brief{Thread: id, Key: in.Key, Title: in.Title, Goal: in.Goal, Nodes: k.Nodes, Known: k.Text, Playbook: pb,
		Finding: in.Finding, Town: plan.TownOffer(c.Town)}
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
	if pb == "" && !in.Quiet { // the town knows how this job is done: the Mayor plans it, not the one responder step
		st.Plan, _ = plan.Route(s, c.Town)
	}
	_, err = c.Pool.Exec(ctx, `update town.work set nodes = $2 where id = $1`, id, k.Nodes)
	return st, err
}

// live is the Work from its plan to its end.
func (w *works) live() (WorkOut, error) {
	if w.doc == nil && w.in.Source == SourceWatch {
		// a finding no responder works on is the overseer's: they pick it up or let it go
		q := cmp.Or(w.in.Notify, w.in.Title) + "\n\nReply investigate for the Mayor to look into it, or done."
		r, timedOut, err := w.ask(q, []string{"investigate", "done"}, 30*24*time.Hour)
		if err != nil || r.From == FromNews || timedOut || r.Text != "investigate" {
			return w.end("unanswered", cmp.Or(map[bool]string{true: "gone"}[r.From == FromNews], map[bool]string{true: "no-reply"}[timedOut], "done"), "", err)
		}
	}
	if w.doc == nil {
		var err error
		if w.doc, err = w.mayorPlan(); err != nil || w.doc == nil {
			return w.end("stopped", cmp.Or(w.halt, "no-plan"), "", err)
		}
	}
	if err := w.savePlan(); err != nil {
		return WorkOut{}, err
	}
	limit := w.set.MaxRounds
	for round := 0; ; {
		if gone, err := w.readNews(); err != nil || gone {
			return w.end("unanswered", "gone", "", err)
		}
		if stopped, err := w.runSteps(); err != nil || stopped != "" {
			return w.end("stopped", stopped, "", err)
		}
		if w.doc.Finished(w.results, w.status) {
			return w.answer(w.ruleAnswer(), "none", "rule", nil)
		}
		if why := w.outOfRounds(round, limit); why != "" {
			r, timedOut, err := w.ask(map[string]string{"out-of-rounds": "This Work used its judge rounds without an answer.",
				"spend-limit": "This Work reached limits.investigation_usd without an answer."}[why]+" Reply more to give it more rounds, or stop.",
				[]string{"more", "stop"}, w.set.QuestionTimeout)
			if err != nil || timedOut || r.Text != "more" {
				return w.end("unanswered", cmp.Or(map[bool]string{true: "gone"}[r.From == FromNews], why), "", err)
			}
			limit = round + w.set.MaxRounds
		}
		round++
		w.round = round
		w.setState(PhaseJudging, map[string]any{"round": round})
		t, err := w.mayorTurn(plan.JudgePrompt(w.brief, w.doc, w.results, w.status, w.fails, w.qa, w.note, nil), round)
		if err != nil || w.halt != "" {
			return w.end("stopped", w.halt, "", err)
		}
		w.note = ""
		switch {
		case t == nil:
			w.note = "the last judge turn failed; judge again"
		case t.Verdict == "answer":
			return w.answer(t.Answer, t.Action, "judge", t.Learn)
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
			r, timedOut, err := w.ask(t.Question+"\n\nWhy: "+t.Why, nil, w.set.QuestionTimeout)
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

// more adds a judge's next steps: at once with autonomy autonomous; with extension the overseer
// says yes, stop, or replies with other steps (YAML). A nil plan afterwards stops the Work.
func (w *works) more(t *plan.Turn, round int) error {
	steps := t.Steps
	if len(steps) == 0 {
		return nil
	}
	if w.set.Autonomy != "autonomous" {
		body, _ := yaml.Marshal(map[string]any{"steps": t.Steps})
		r, timedOut, err := w.ask("The Mayor wants another round: "+t.Why+"\n\n"+string(body)+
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

// answer ends the Work with its answer. One that asks the overseer to act (approval, merge or
// direction) waits for them to say it is done, or for its finding to go, first.
func (w *works) answer(text, action, by string, learn *plan.Learn) (WorkOut, error) {
	w.setState("", map[string]any{"answer": runes.Cut(text, 4000, ""), "by": by})
	if action != "" && action != "none" {
		if _, _, err := w.ask(text, []string{"done"}, 30*24*time.Hour); err != nil {
			return WorkOut{}, err
		}
	}
	reason := map[bool]string{true: "gone"}[w.news.State == NewsGone]
	if learn != nil && learn.None == "" {
		if err := w.unit(Unit{Name: UnitLearn}, func(rec *Rec) error {
			_, err := dbos.RunAsStep(w.ctx, func(ctx context.Context) (bool, error) {
				return true, w.c.learn(ctx, w.work, w.short, w.brief.Nodes, learn)
			}, dbos.WithStepName("playbook"))
			return err
		}); err != nil {
			return WorkOut{}, err
		}
	}
	return w.end("answered", reason, text, nil)
}

// end finishes the Work: what it learned into its knowledge node, a record of how it ended, its
// row deleted.
func (w *works) end(outcome, reason, answer string, err error) (WorkOut, error) {
	if err != nil {
		return WorkOut{}, err
	}
	out := WorkOut{Outcome: outcome, Reason: reason}
	err = w.unit(Unit{Name: UnitAnswer}, func(rec *Rec) error {
		rec.Labels["outcome"], rec.Labels["reason"], rec.Labels["by"] = outcome, reason, w.in.Source
		rec.Measures["round"], rec.Measures["turns"] = float64(w.round), float64(w.turns)
		_, err := dbos.RunAsStep(w.ctx, func(ctx context.Context) (bool, error) {
			return true, w.c.finish(ctx, w.work, w.short, w.in, w.brief.Nodes, out, answer, w.round)
		}, dbos.WithStepName("finish"))
		return err
	})
	return out, err
}

// setState merges into the Work's state what a person reads (phase "" keeps the phase), as a step.
func (w *works) setState(phase string, more map[string]any) {
	if more == nil {
		more = map[string]any{}
	}
	if phase != "" {
		more["phase"] = phase
	}
	b, _ := json.Marshal(more)
	w.units++ // names the step; the unit counter is the workflow's own
	dbos.RunAsStep(w.ctx, func(ctx context.Context) (bool, error) {
		_, err := w.c.Pool.Exec(ctx, `update town.work set state = state || $2 where id = $1`, w.work, b)
		return true, err
	}, dbos.WithStepName(fmt.Sprintf("state:%d", w.units)))
}

// ask is WaitForPerson for the Work, as the unit ask: its phase is waiting meanwhile, and its
// finding's news may end the wait (FromNews) when the finding is gone.
func (w *works) ask(question string, options []string, timeout time.Duration) (Reply, bool, error) {
	var r Reply
	var timedOut bool
	w.setState(PhaseWaiting, nil)
	err := w.unit(Unit{Name: UnitAsk}, func(rec *Rec) error {
		var err error
		w.waits++
		r, timedOut, err = WaitForPerson(w.ctx, w.c, Ask{Question: question, Options: options, Timeout: timeout, News: w.readNews})
		rec.Labels["outcome"] = map[bool]string{true: "timed-out", false: cmp.Or(map[bool]string{true: "gone"}[r.From == FromNews], "replied")}[timedOut]
		return err
	})
	w.setState(PhaseRunning, nil)
	return r, timedOut, err
}

// readNews takes the news its watch sent about the finding (none for an ask or a job) and keeps
// it on the Work's state; true when the finding is gone.
func (w *works) readNews() (bool, error) {
	if w.in.Source != SourceWatch {
		return false, nil
	}
	ns, err := readNews(w.ctx)
	if err != nil || len(ns) == 0 {
		return false, err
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
	w.setState(PhaseRunning, map[string]any{"plan": w.doc})
	return nil
}

// StopWork cancels a Work and the runs it has going (pw work stop), takes its waits out of the
// cache, and ends it: a record of kind work (stopped), its row deleted. What it learned so far is
// in its runs' records; knowledge gets nothing from a Work that was stopped.
func (c *Core) StopWork(ctx context.Context, id string) error {
	var in WorkIn
	if err := c.Pool.QueryRow(ctx, `select key, source, coalesce(watch, '') from town.work where id = $1`, id).Scan(&in.Key, &in.Source, &in.Watch); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrNoWorkflow
		}
		return err
	}
	if err := dbos.CancelWorkflow(c.F.Ctx, id, dbos.WithCancelChildren()); err != nil {
		return err
	}
	c.Waits.drop(id)
	return c.finish(ctx, id, "", in, nil, WorkOut{Outcome: "stopped", Reason: "cancelled"}, "", 0)
}

// finish is a Work's end in the database: what it learned onto its knowledge node (not for a
// stopped one), then in one transaction its record and the row's delete.
func (c *Core) finish(ctx context.Context, id, short string, in WorkIn, nodes []string, out WorkOut, answer string, rounds int) error {
	if out.Outcome != "stopped" {
		if err := c.toKnowledge(ctx, id, short, in, nodes, out, answer); err != nil {
			return err
		}
	}
	err := pgx.BeginFunc(ctx, c.Pool, func(tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, `insert into town.record (kind, name, work, labels, measures)
			select $1, $2, $3, jsonb_strip_nulls(jsonb_build_object('outcome', $4::text, 'reason', nullif($5, ''), 'source', $6::text,
				'watch', nullif($7, ''))), jsonb_build_object('rounds', $8::int, 'cost_usd', `+Spent(`work = $3`)+`)
			where exists (select 1 from town.work where id = $3)`, RecordWork, in.Key, id, out.Outcome, out.Reason, in.Source, in.Watch, rounds)
		if err != nil || tag.RowsAffected() == 0 {
			return err // ended already (pw work stop)
		}
		_, err = tx.Exec(ctx, `delete from town.work where id = $1`, id)
		return err
	})
	return err
}
