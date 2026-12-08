package flow

// The investigation, run as the work workflow: route, playbook and a plan (the responder or a
// Mayor turn), then rounds (start every ready step as a child agent workflow, wait for all), then
// a Mayor judge turn (answer, more, ask), capped by limits.max_rounds and limits.investigation_usd.
// Everything that can vary comes from a saved step or child workflow, so a replay makes the same
// moves. Each named piece runs as a unit through run.unit (unit.go).

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/dbos-inc/dbos-transact-golang/dbos"
	"gopkg.in/yaml.v3"

	"github.com/asitha-w/pw-town/internal/inbox"
	"github.com/asitha-w/pw-town/internal/plan"
	"github.com/asitha-w/pw-town/internal/runes"
	"github.com/asitha-w/pw-town/internal/town"
	"github.com/asitha-w/pw-town/internal/watch"
)

// InvestigationIn is the investigation workflow's input.
type InvestigationIn struct {
	ID     string `json:"id"`
	Thread string `json:"thread"`
}

// InvestigationOut is how it ended.
type InvestigationOut struct {
	Outcome string `json:"outcome"` // answered | asked | stopped
	Reason  string `json:"reason,omitempty"`
}

// StepIn is the agent workflow's input. The task token is not in it: the runner
// claims it with POST /v1/tasks/<id>/claim.
type StepIn struct {
	Task     string     `json:"task"` // the task id: workflow id and tasks.id
	Role     string     `json:"role"` // worker | mayor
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
	RQ      string          `json:"rq,omitempty"`
	Notes   string          `json:"notes,omitempty"`
	// A parked step's question (pw question).
	Question string   `json:"question,omitempty"`
	Options  []string `json:"options,omitempty"`
}

// invStart is what the start transaction reads.
type invStart struct {
	Closed   bool
	Brief    plan.Brief
	Plan     *plan.Doc
	Route    string
	Watch    string
	Settings invSettings
	Follows  string   // a later look: the first investigation of its chain
	Uses     []string // a later look: the only connections its steps may use; nil: no such bound
}

// invSettings are the settings of town.yaml that steer the investigation's control flow, as they
// were when it started: recorded in the start step, so a replay after pw config set and a
// restart takes the same path. A running investigation keeps them; the next one reads the new.
type invSettings struct {
	Autonomy          string
	MaxRounds         int
	InvestigationUSD  float64
	QuestionTimeout   time.Duration
	OnQuestionTimeout string
	// A later look counts against its chain's limits: the rounds and spend of those before it.
	UsedRounds int
	SpentUSD   float64
}

// checked is a plan, or why it was refused, as a saved step: the checks read town.yaml.
type checked struct {
	Doc *plan.Doc
	Err string
}

// inv is one run of the workflow; it lives only as long as the call (all state is replayed).
type inv struct {
	run
	id      string
	round   int // the judge round under way: 0 until the first judge turn
	brief   plan.Brief
	doc     *plan.Doc
	version int
	results map[string]any
	status  map[string]string
	fails   map[string]string
	attempt map[string]int
	turns   int
	waits   int
	qa      []plan.Exchange
	note    string
	parks   map[string]parked  // parked steps by id, waiting for the judge or you
	cont    map[string]resumed // the continuation each resumed step starts with next
	prompts map[string]string  // each agent step's first prompt, which its continuations repeat
	ks      map[string]int     // continuations of each step's current attempt
	known   string             // describe text of the investigation's nodes, for worker prompts
	set     invSettings        // the settings it started with
	cfg     *town.Config       // the town as its plans see it: a later look's has only its connections
	follows string             // a later look: the first investigation of its chain
}

// parked is a step whose worker asked a question (pw question) and ended.
type parked struct {
	plan.Park
	Task string // its task id
}

// resumed is the next run of a parked step: its continuation number and prompt.
type resumed struct {
	K      int
	Prompt string
}

func (c *Core) investigation(ctx dbos.Context, in InvestigationIn) (InvestigationOut, error) {
	r := &inv{run: run{c: c, ctx: ctx, wf: WfWork, threadID: in.Thread}, id: in.ID, results: map[string]any{}, status: map[string]string{},
		fails: map[string]string{}, attempt: map[string]int{}, parks: map[string]parked{}, cont: map[string]resumed{}, prompts: map[string]string{}, ks: map[string]int{}}
	// The start reads are the part a burst of investigations runs together: they wait for a start
	// slot, so a hundred at once queue here and leave the pool to the API and the rest of the town.
	release, err := c.startSlot(ctx)
	if err != nil {
		return InvestigationOut{}, err
	}
	var st invStart
	err = r.unit(Unit{Name: UnitRoute}, func(rec *Rec) error {
		var err error
		st, err = dbos.RunAsTransaction(ctx, c.F.DS, func(tctx context.Context, tx dbos.Tx) (invStart, error) {
			return c.startInvestigation(tctx, tx, in)
		}, dbos.WithStepName("start"))
		r.watch = st.Watch
		rec.Labels["route"], rec.Labels["outcome"] = st.Route, map[bool]string{true: "closed", false: "open"}[st.Closed]
		return err
	})
	if err != nil || st.Closed {
		release()
		return InvestigationOut{Outcome: "stopped", Reason: "closed"}, err
	}
	r.brief, r.set, r.cfg, r.follows = st.Brief, st.Settings, c.narrow(st.Uses), st.Follows
	r.attrs(0)
	// the playbook first: the Mayor plans from how the town does this job, when it knows
	err = r.unit(Unit{Name: UnitPlaybook}, func(rec *Rec) error {
		var err error
		r.brief.Playbook, err = dbos.RunAsStep(ctx, func(sctx context.Context) (string, error) {
			return c.bestPlaybook(sctx, r.brief.Goal)
		}, dbos.WithStepName("playbook"))
		rec.Labels["playbook"] = r.playbook()
		return err
	})
	release()
	if err != nil {
		return InvestigationOut{}, err
	}
	by := st.Route
	r.doc = st.Plan
	if r.brief.Playbook != "" {
		r.doc = nil // the town knows how this job is done: the Mayor plans it, not the watch's one step
	}
	if r.doc == nil {
		if r.doc, err = r.mayorPlan(); err != nil || r.doc == nil {
			return r.stop(cmp.Or(r.halt, "no-plan"), err)
		}
		by = "mayor"
	}
	if err := r.savePlan(by); err != nil {
		return InvestigationOut{}, err
	}
	var k known
	if err := r.unit(Unit{Name: UnitKnow}, func(rec *Rec) error {
		var err error
		k, err = dbos.RunAsStep(ctx, func(sctx context.Context) (known, error) {
			return c.knownNodes(sctx, r.id, r.threadID, r.brief.Goal, r.brief.Nodes, r.doc.Nodes)
		}, dbos.WithStepName("knowledge"))
		rec.Labels["know"], rec.Measures["nodes"] = "load", float64(len(k.Nodes))
		return err
	}); err != nil {
		return InvestigationOut{}, err
	}
	r.brief.Nodes, r.brief.Known, r.known = k.Nodes, k.Text, k.Text
	limit := r.set.MaxRounds - r.set.UsedRounds
	for round := 0; ; {
		if stopped, err := r.runSteps(); err != nil || stopped != "" {
			return r.stop(stopped, err)
		}
		if r.doc.Finished(r.results, r.status) {
			return r.answer(r.ruleAnswer(), "", nil, "rule", nil)
		}
		if why := r.outOfRounds(round, limit); why != "" {
			more, err := r.askMore(why)
			if err != nil || !more {
				return r.unanswered(why, err)
			}
			limit = round + r.set.MaxRounds
		}
		round++
		r.attrs(round)
		if c.Hook != nil {
			c.Hook(fmt.Sprintf("judge:%d", round))
		}
		views := map[string]plan.Park{}
		for id, p := range r.parks {
			views[id] = p.Park
		}
		t, err := r.mayorTurn(plan.JudgePrompt(r.brief, r.doc, r.results, r.status, r.fails, r.qa, r.note, views), round)
		if err != nil || r.halt != "" {
			return r.stop(r.halt, err)
		}
		r.note = ""
		askedFor := false
		if t != nil && t.Verdict != "answer" {
			if askedFor, err = r.answerParked(t); err != nil {
				return InvestigationOut{}, err
			}
		}
		switch {
		case t == nil:
			r.note = "the last judge turn failed; judge again"
		case t.Verdict == "answer":
			return r.answer(t.Answer, t.Action, t.Evidence, "judge", t.Learn)
		case t.Verdict == "later":
			return r.later(t)
		case t.Verdict == "more" && len(t.Steps) == 0: // only replies to parked workers
		case t.Verdict == "ask" && askedFor: // the parked worker's question went to you
		case t.Verdict == "more":
			steps, stopped, err := r.confirm(t)
			if err != nil || stopped {
				return r.stop("no-plan", err)
			}
			added, err := r.check(fmt.Sprintf("steps-check:%d", round), func() (*plan.Doc, error) {
				d := *r.doc
				d.Steps = slices.Clone(r.doc.Steps)
				return &d, d.Add(slices.Clone(steps), r.cfg)
			})
			if err != nil {
				return InvestigationOut{}, err
			}
			if added.Err != "" {
				r.note = "your steps were refused: " + added.Err
				continue
			}
			r.doc = added.Doc
			if err := r.savePlan("judge"); err != nil {
				return InvestigationOut{}, err
			}
		case t.Verdict == "ask":
			reply, timedOut, err := r.wait("question", t.Question+"\n\nWhy: "+t.Why, MsgReply, r.set.QuestionTimeout, r.set.OnQuestionTimeout)
			if err != nil {
				return InvestigationOut{}, err
			}
			if timedOut {
				if r.set.OnQuestionTimeout == "fail" {
					return r.unanswered("no-reply", nil)
				}
				reply = "No reply came in time. Go on with your best assumption and say so in the answer."
			}
			r.qa = append(r.qa, plan.Exchange{Question: t.Question, Reply: reply})
		}
	}
}

// startInvestigation reads the investigation and its Thread, routes it, and sets the Thread to
// investigating, in one transaction.
func (c *Core) startInvestigation(ctx context.Context, tx dbos.Tx, in InvestigationIn) (invStart, error) {
	var st invStart
	var outcome, route *string
	var s plan.Subject
	var key, summary, details string
	err := tx.QueryRow(ctx, `select i.outcome, i.route, i.goal, i.nodes, t.key, t.title, coalesce(t.summary,''),
		t.source, coalesce(t.watch,''), coalesce((select array_agg(e->>'text') from jsonb_array_elements(t.details->'said') e), '{}'),
		coalesce(t.details::text, '{}'), coalesce(i.follows, ''), i.uses
		from town.investigations i join town.threads t on t.id = i.thread_id where i.id = $1`, in.ID).
		Scan(&outcome, &route, &s.Goal, &s.Nodes, &key, &st.Brief.Title, &summary, &s.Source, &s.Watch, &st.Brief.Said, &details, &st.Follows, &st.Uses)
	if err != nil {
		return st, fmt.Errorf("investigation %s: %w", in.ID, err)
	}
	if outcome != nil {
		st.Closed = true
		return st, nil
	}
	st.Brief.Thread, st.Brief.Key, st.Brief.Summary, st.Brief.Goal, st.Brief.Nodes = in.Thread, key, summary, s.Goal, s.Nodes
	// on the transaction, never the pool: this transaction holds a connection, and a second one
	// from the pool can wait for ever when every connection is held by such a transaction
	if err := LoadPlaybooks(ctx, tx, c.Town); err != nil {
		return st, err
	}
	st.Brief.Town, st.Watch = plan.TownOffer(c.narrow(st.Uses)), s.Watch
	st.Settings = invSettings{Autonomy: c.Town.Autonomy, MaxRounds: c.Town.Limits.MaxRounds, InvestigationUSD: c.Town.Limits.InvestigationUSD,
		QuestionTimeout: c.Town.HITL.QuestionTimeout.D(), OnQuestionTimeout: c.Town.HITL.OnQuestionTimeout}
	if st.Follows != "" {
		if err := tx.QueryRow(ctx, `select coalesce(sum(rounds), 0), coalesce((select sum(cost_usd) from town.usage where investigation in
			(select id from town.investigations where (id = $1 or follows = $1) and id <> $2)), 0)::float8
			from town.investigations where (id = $1 or follows = $1) and id <> $2`, st.Follows, in.ID).Scan(&st.Settings.UsedRounds, &st.Settings.SpentUSD); err != nil {
			return st, err
		}
	}
	if route != nil && *route == plan.RouteResponder && s.Source == "job" {
		var body string
		if tx.QueryRow(ctx, `select body from town.defs where kind = 'job' and name = $1 and state in ('active','paused')`,
			strings.TrimPrefix(key, "job/")).Scan(&body) == nil {
			if j, err := town.ParseJob(body, nil); err == nil {
				s.Respond, s.Role = s.Goal, j.Role // the job's goal is its one step, worked as its role
			}
		}
	}
	s.Source = subjectSource(s.Source)
	if route != nil && *route == plan.RouteResponder && s.Watch != "" {
		s.Respond = s.Goal
		// the responder works on this one finding: without it the worker would have to guess which
		s.Finding = fmt.Sprintf("key: %s\nsummary: %s\ndetails: %s", key, st.Brief.Title, runes.Cut(details, 2500, "…"))
		st.Brief.Finding = s.Finding
		var body string
		if tx.QueryRow(ctx, `select body from town.defs where kind = 'watch' and name = $1 and state = 'active'`, s.Watch).Scan(&body) == nil {
			if spec, err := watch.Parse(body); err == nil {
				s.Role = spec.Role
				for _, id := range c.watchConnections(*spec) { // only those a runner serves
					s.Uses = append(s.Uses, id)
				}
			}
		}
	}
	st.Plan, st.Route = plan.Route(s, c.Town)
	_, err = tx.Exec(ctx, `update town.investigations set route = $2 where id = $1`, in.ID, st.Route)
	if err == nil {
		err = inbox.SetThreadWork(ctx, tx, in.Thread, "investigating")
	}
	return st, err
}

// later ends the investigation with a later look: intake, started as a child and delayed by the
// turn's after, starts a new investigation on the same Thread. That one may use only the connections
// this one's steps used, and counts against the rounds and spend of the chain it continues. The
// end comes first, so the look never finds its Thread still held by this one. The delayed child is
// DBOS's: it survives a restart and fires once (its id is this one's).
func (r *inv) later(t *plan.Turn) (InvestigationOut, error) {
	after, _ := plan.LaterAfter(t.After) // checked with the turn (plan.CheckTurn)
	uses := []string{}                   // not nil: a look whose steps used no connection may use none
	for _, s := range r.doc.Steps {
		for _, u := range s.Uses {
			if !slices.Contains(uses, u) {
				uses = append(uses, u)
			}
		}
	}
	slices.Sort(uses)
	sig := Signal{Kind: SigLater, Thread: r.threadID, By: "mayor", Follows: cmp.Or(r.follows, r.id), Uses: uses, After: r.id}
	out, err := r.end("unanswered", "later", nil)
	if err != nil {
		return out, err
	}
	if err := r.unit(Unit{Name: UnitLater}, func(rec *Rec) error {
		rec.Measures["after_s"], rec.Measures["connections"] = after.Seconds(), float64(len(uses))
		_, err := dbos.RunWorkflow(r.ctx, r.c.intake, sig, dbos.WithWorkflowID(r.id+".later"), dbos.WithQueue(r.c.F.Queues[QueueCore]),
			dbos.WithDelay(after), dbos.WithWorkflowAttributes(attrs(WfIntake, r.threadID, map[string]any{"signal": SigLater})))
		return err
	}); err != nil {
		return InvestigationOut{}, err
	}
	if r.c.Hook != nil {
		r.c.Hook("later")
	}
	return out, nil
}

// narrow is the town as a later look's plans see it: only the connections in uses (nil: all).
func (c *Core) narrow(uses []string) *town.Config {
	if uses == nil {
		return c.Town
	}
	n := *c.Town
	n.Connections = map[string]town.Connection{}
	for _, u := range uses {
		if k, ok := c.Town.Connections[u]; ok {
			n.Connections[u] = k
		}
	}
	return &n
}

// subjectSource is a Thread's source as routing sees it: event, alert or question.
func subjectSource(threadSource string) string {
	switch threadSource {
	case "watch":
		return "event"
	case "alert":
		return "alert"
	}
	return "question"
}

func (r *inv) attrs(round int) {
	r.round = round
	wf, err := dbos.GetWorkflowID(r.ctx)
	if err == nil {
		dbos.SetWorkflowAttributes(r.ctx, wf, attrs(WfWork, r.threadID, map[string]any{"round": round}), dbos.WithMergeAttributes())
	}
}

// playbook is whether the Mayor plans from a playbook, as a label.
func (r *inv) playbook() string {
	return map[bool]string{true: "yes", false: "no"}[r.brief.Playbook != ""]
}

// savePlan stores the plan as its next version.
func (r *inv) savePlan(by string) error {
	r.version++
	for i := range r.doc.Steps { // every agent step has a name before the plan is stored
		if s := &r.doc.Steps[i]; s.Do == plan.DoAgent && s.Name == "" {
			s.Name = r.name(s.ID, s.Prompt, s.Uses)
		}
	}
	body, err := json.Marshal(r.doc)
	if err != nil {
		return err
	}
	return r.unit(Unit{Name: UnitRecord}, func(rec *Rec) error {
		_, err := dbos.RunAsTransaction(r.ctx, r.c.F.DS, func(ctx context.Context, tx dbos.Tx) (bool, error) {
			_, err := tx.Exec(ctx, `insert into town.plans (investigation, version, body, written_by) values ($1, $2, $3, $4)
				on conflict do nothing`, r.id, r.version, body, by)
			return true, err
		}, dbos.WithStepName(fmt.Sprintf("plan-v%d", r.version)))
		rec.Labels["record"], rec.Labels["by"], rec.Measures["version"], rec.Measures["steps"] = "plan", by, float64(r.version), float64(len(r.doc.Steps))
		return err
	})
}

// mayorPlan is the first Mayor turn; when it gives no valid plan, the Thread waits on you for one
// (pw plan submit), up to three times; pw plan stop ends the investigation (no-plan).
func (r *inv) mayorPlan() (*plan.Doc, error) {
	t, err := r.mayorTurn(plan.PlanPrompt(r.brief), 0)
	if err != nil || r.halt != "" {
		return nil, err
	}
	why := "The Mayor's planning turn failed."
	if t != nil && t.Plan != nil {
		v, err := r.check("plan-check", func() (*plan.Doc, error) { return t.Plan, t.Plan.Validate(r.cfg) })
		if err != nil {
			return nil, err
		}
		if v.Err == "" {
			return v.Doc, nil
		}
		why = "The Mayor's plan was refused: " + v.Err
	}
	for i := range 3 {
		reply, timedOut, err := r.wait("plan", why+"\nWrite one: pw plan submit "+r.id+" <file>", MsgPlan, 7*24*time.Hour, "fail")
		if err != nil || timedOut || strings.TrimSpace(reply) == "stop" {
			return nil, err
		}
		p, err := r.check(fmt.Sprintf("plan-parse:%d", i), func() (*plan.Doc, error) { return plan.Parse([]byte(reply), r.cfg) })
		if err != nil || p.Err == "" {
			return p.Doc, err
		}
		why = p.Err
	}
	return nil, nil
}

// check runs a plan check that reads town.yaml as a saved step: a replay gets the same outcome
// and the same plan (the checks fill defaults) whatever town.yaml says by then.
func (r *inv) check(name string, f func() (*plan.Doc, error)) (checked, error) {
	return dbos.RunAsStep(r.ctx, func(context.Context) (checked, error) {
		d, err := f()
		if err != nil {
			return checked{Err: err.Error()}, nil
		}
		return checked{Doc: d}, nil
	}, dbos.WithStepName(name))
}

// name is <domain>-<goal> for an agent step the plan did not name. The domain is the watch that
// opened the Thread, else the first system the Thread is about, else the first connection the step
// uses. The goal is the finding's key for a watch's responder, the step id when it is a word, else
// the first words of the prompt.
func (r *inv) name(id, prompt string, uses []string) string {
	domain, goal := r.watch, id
	for _, n := range r.brief.Nodes {
		if s, ok := strings.CutPrefix(n, "system/"); ok && domain == "" {
			domain = s
		}
	}
	if domain == "" {
		domain = cmp.Or(strings.Join(uses[:min(len(uses), 1)], ""), "town")
	}
	switch {
	case r.watch != "" && id == "respond":
		goal = r.brief.Key
	case len(id) < 3:
		goal = strings.Join(strings.Fields(prompt)[:min(len(strings.Fields(prompt)), 5)], " ")
	}
	return plan.AgentName(domain, goal)
}

// mayorTurn runs one Mayor turn (plan or judge) with one retry, each attempt the unit judge; nil
// means both attempts failed or gave no turn, or a gate stopped it (r.halt).
func (r *inv) mayorTurn(prompt string, round int) (*plan.Turn, error) {
	for range 2 {
		var t *plan.Turn
		err := r.unit(Unit{Name: UnitJudge, Gated: true}, func(rec *Rec) error {
			r.turns++
			task := fmt.Sprintf("%s.mayor.%d", r.id, r.turns)
			h, err := r.startStep(task, StepIn{Task: task, Role: "mayor", Prompt: prompt, Profile: "mayor",
				Settings: r.c.capped(r.c.Town.AgentSettings("mayor"))}, QueueStaff, "mayor", 1, r.name(fmt.Sprintf("mayor-turn-%d", r.turns), "", nil))
			if err != nil {
				return err
			}
			out, err := r.agent(task, "mayor", "mayor", "", h, 1, round, true)
			if err != nil {
				return err
			}
			var turn plan.Turn
			rec.Labels["turn"], rec.Labels["outcome"], rec.Labels["playbook"] = map[bool]string{true: "plan", false: "judge"}[round == 0], "no-turn", r.playbook()
			rec.Measures["round"] = float64(round)
			if out.Outcome == "result" && json.Unmarshal(out.Result, &turn) == nil {
				t, rec.Labels["outcome"] = &turn, verdictLabel(cmp.Or(turn.Verdict, "plan"))
			}
			return nil
		})
		if err != nil || r.halt != "" || t != nil {
			return t, err
		}
	}
	return nil, nil
}

// verdictLabel is a Mayor verdict as a record's label: only the words the workflow acts on, so a
// model's free text never reaches a label.
func verdictLabel(v string) string {
	switch v {
	case "plan", "answer", "more", "ask", "later":
		return v
	}
	return "other"
}

// agent waits for an agent workflow and writes its end to its task row (round: the judge round a
// Mayor turn counts for, 0 for a worker), as the unit agent. role is worker or mayor, profile the
// town profile or role it ran under, step the plan step's id (a worker's only). A parked worker's
// row is parked already: it is written when the step ends for good, unless always.
func (r *inv) agent(task, role, profile, step string, h dbos.WorkflowHandle[StepOut], attempt, round int, always bool) (StepOut, error) {
	var out StepOut
	err := r.unit(Unit{Name: UnitAgent}, func(rec *Rec) error {
		var err error
		if out, err = stepResult(h); err != nil {
			return err
		}
		rec.Child, rec.Task = task, task
		rec.Labels["role"], rec.Labels["profile"], rec.Labels["outcome"] = role, profile, out.Outcome
		if step != "" {
			rec.Labels["step"] = step
		}
		if out.Reason != "" {
			rec.Labels["reason"] = out.Reason
		}
		rec.Measures["attempt"], rec.Measures["round"] = float64(attempt), float64(r.round)
		if out.Outcome == "parked" && !always {
			return nil
		}
		return r.record(task, out, round)
	})
	return out, err
}

// StepDeadline bounds an agent workflow from the moment a runner takes it: longer than one Claude run
// (runner.MaxRun) and its outcome. A step whose runner died mid-run and never came back is cancelled
// by DBOS at its deadline, and the investigation sees a failed step instead of waiting for good. A step
// still on its queue has no deadline yet: it waits for a runner (awaitRunners asks you to start one).
var StepDeadline = 2 * time.Hour

// stepResult waits for a step. DBOS cancels a step at its deadline, and records that for the
// waiting investigation as an awaited workflow cancelled; that is the step failing (deadline), so
// the investigation retries or judges it as any other failure.
func stepResult(h dbos.WorkflowHandle[StepOut]) (StepOut, error) {
	out, err := h.GetResult()
	if errors.Is(err, dbos.ErrAwaitedWorkflowCancelled) {
		return StepOut{Outcome: "failed", Reason: "deadline"}, nil
	}
	return out, err
}

// startStep creates the step's task row (unclaimed) and enqueues its agent workflow.
func (r *inv) startStep(task string, in StepIn, queue, step string, attempt int, name string) (dbos.WorkflowHandle[StepOut], error) {
	_, err := dbos.RunAsStep(r.ctx, func(ctx context.Context) (bool, error) {
		scope, _ := json.Marshal(map[string]any{"connections": in.Uses})
		_, err := r.c.Pool.Exec(ctx, `insert into town.tasks (id, kind, investigation, plan_version, step, attempt, continuation, queue, profile,
			token_hash, scope, expires_at, name) values ($1, 'step', $2, $3, $4, $5, $9, $6, $7, '', $8, now() + make_interval(secs => $11), $10)
			on conflict (id) do nothing`, task, r.id, r.version, step, attempt, queue, in.Profile, scope, r.cont[step].K, name, StepDeadline.Seconds())
		return true, err
	}, dbos.WithStepName("task:"+task))
	if err != nil {
		return nil, err
	}
	return dbos.Enqueue[StepOut](r.ctx, queue, WfAgent, in, dbos.WithEnqueueWorkflowID(task), dbos.WithEnqueueTimeout(StepDeadline),
		dbos.WithEnqueueAttributes(attrs(WfAgent, r.threadID, map[string]any{"investigation": r.id, "step": step,
			"attempt": attempt, "name": name, "profile": in.Profile})))
}

// record writes a step's end to its task row (a no-op when the result route already did).
func (r *inv) record(task string, out StepOut, round int) error {
	_, err := dbos.RunAsTransaction(r.ctx, r.c.F.DS, func(ctx context.Context, tx dbos.Tx) (bool, error) {
		state := "done"
		if out.Outcome != "result" {
			state = "failed"
		}
		var res any
		if len(out.Result) > 0 {
			res = string(out.Result)
		}
		_, err := tx.Exec(ctx, `update town.tasks set state = $2, result = coalesce(result, $3::jsonb), fail_reason = $4,
			ended_at = coalesce(ended_at, now()) where id = $1 and state in ('running', 'parked')`, task, state, res, nilIfEmpty(out.Reason))
		if err == nil {
			err = inbox.ExpireTells(ctx, tx, "task:"+task) // messages it never read
		}
		if err == nil && round > 0 {
			_, err = tx.Exec(ctx, `update town.investigations set rounds = greatest(rounds, $2) where id = $1`, r.id, round)
		}
		return true, err
	}, dbos.WithStepName("end:"+task))
	return err
}

// runSteps runs ready steps until none are ready, each set of them the unit rounds: agent steps
// start together as child workflows, ask steps wait on you meanwhile, then every child is awaited.
// A failed agent step is tried once more. It returns a stop reason when a runner never came or a
// gate stopped new work.
func (r *inv) runSteps() (string, error) {
	for {
		var run []plan.Step
		skipped := false
		for _, s := range r.doc.Ready(r.status) {
			if s.Skips(r.results, r.status) {
				r.status[s.ID], skipped = plan.Skipped, true
			} else {
				run = append(run, s)
			}
		}
		if len(run) == 0 {
			if skipped {
				continue // a skipped step may make its dependents ready
			}
			return "", nil
		}
		if ok, err := r.awaitRunners(run); err != nil || !ok {
			return "no-runner", err
		}
		if err := r.unit(Unit{Name: UnitRounds, Gated: true}, func(rec *Rec) error {
			rec.Measures["round"], rec.Measures["steps"] = float64(r.round), float64(len(run))
			return r.batch(run)
		}); err != nil || r.halt != "" {
			return r.halt, err
		}
	}
}

// batch starts a set of ready steps together, waits on you for its ask steps, then awaits each
// agent step.
func (r *inv) batch(run []plan.Step) error {
	type started struct {
		s       plan.Step
		task    string
		profile string
		step    dbos.WorkflowHandle[StepOut]
	}
	var hs []started
	for _, s := range run {
		c, resume := r.cont[s.ID]
		if !resume {
			r.attempt[s.ID]++
			r.ks[s.ID] = 0
		}
		task := fmt.Sprintf("%s.%s.%d", r.id, s.ID, r.attempt[s.ID])
		if resume { // a park is not a retry: same attempt, the next continuation
			task += fmt.Sprintf(".c%d", c.K)
		}
		h := started{s: s, task: task}
		var err error
		switch s.Do {
		case plan.DoAgent:
			inputs := map[string]any{}
			for _, a := range s.After {
				if res, ok := r.results[a]; ok {
					inputs[a] = res
				}
			}
			set := r.c.capped(s.Settings(r.c.Town))
			profile := "worker"
			if s.Agent != nil && s.Agent.Name != "" {
				profile = s.Agent.Name
			}
			if role, ok := r.c.Town.Roles[s.Role]; ok { // the task row shows the role; the role may name its model
				profile = role.Name
				if role.Model != "" {
					set.Model = role.Model
				}
			}
			prompt := plan.WorkerPrompt(r.doc.Goal, s, inputs, r.known, r.threadID, r.cfg)
			if resume {
				prompt = c.Prompt
			} else {
				r.prompts[s.ID] = prompt
			}
			h.profile = profile
			h.step, err = r.startStep(task, StepIn{Task: task, Role: "worker", Prompt: prompt,
				Profile: profile, Settings: set, Uses: s.Uses}, s.Queue, s.ID, r.attempt[s.ID], s.Name)
			delete(r.cont, s.ID)
		}
		if err != nil {
			return err
		}
		if s.Do != plan.DoAsk { // an ask step has no child workflow: it waits on you below
			hs = append(hs, h)
		}
	}
	for _, s := range run {
		if s.Do != plan.DoAsk {
			continue
		}
		reply, timedOut, err := r.wait("question", s.Question, MsgReply, r.set.QuestionTimeout, "fail")
		if err != nil {
			return err
		}
		if timedOut {
			r.status[s.ID], r.fails[s.ID] = plan.Failed, "no-reply"
		} else {
			r.status[s.ID], r.results[s.ID] = plan.Finished, map[string]any{"finding": reply, "confidence": 1.0, "by": "overseer"}
		}
	}
	for _, h := range hs {
		out, err := r.agent(h.task, "worker", h.profile, h.s.ID, h.step, r.attempt[h.s.ID], 0, false)
		if err != nil {
			return err
		}
		if out.Outcome == "parked" { // the task row is parked already (pw question); the judge sees it
			r.status[h.s.ID] = plan.Parked
			r.parks[h.s.ID] = parked{Park: plan.Park{Question: out.Question, Notes: out.Notes, Options: out.Options}, Task: h.task}
			continue
		}
		var res map[string]any
		if out.Outcome == "result" && json.Unmarshal(out.Result, &res) == nil {
			r.status[h.s.ID], r.results[h.s.ID] = plan.Finished, res
		} else if r.attempt[h.s.ID] < 2 {
			delete(r.status, h.s.ID) // ready again: the one retry
		} else {
			r.status[h.s.ID], r.fails[h.s.ID] = plan.Failed, out.Reason
		}
	}
	return nil
}

// awaitRunners checks that every connection the steps need has a live runner; if one has not, the
// Thread waits on you (start it) and the check runs again when a runner heartbeats.
func (r *inv) awaitRunners(steps []plan.Step) (bool, error) {
	for {
		missing, err := dbos.RunAsStep(r.ctx, func(ctx context.Context) ([]string, error) {
			var need []string
			for _, s := range steps {
				if s.Do == plan.DoAgent && !slices.Contains(need, s.Queue) {
					need = append(need, s.Queue)
				}
			}
			var missing []string
			err := r.c.Pool.QueryRow(ctx, `select coalesce(array_agg(q), '{}') from unnest($1::text[]) q where not exists
				(select 1 from town.runners where q = any(serves) and last_seen_at > now() - interval '60 seconds')`, need).Scan(&missing)
			return missing, err
		}, dbos.WithStepName("runners"))
		if err != nil || len(missing) == 0 {
			return err == nil, err
		}
		_, timedOut, err := r.wait("runner", "Start the runner that serves these queues: pw up\n"+RunnerNeeds+strings.Join(missing, " "),
			MsgRunner, 24*time.Hour, "fail")
		if err != nil || timedOut {
			return false, err
		}
	}
}

// RunnerNeeds starts the line of a runner row's body that names the queues it waits for; the
// heartbeat handler reads it to wake the investigation.
const RunnerNeeds = "Needs: "

// confirm is the autonomy dial: with extension each judge `more` waits on you (pw plan ok, or
// pw plan submit with other steps); with autonomous it runs.
func (r *inv) confirm(t *plan.Turn) ([]plan.Step, bool, error) {
	if r.set.Autonomy == "autonomous" {
		return t.Steps, false, nil
	}
	body, _ := yaml.Marshal(map[string]any{"steps": t.Steps})
	reply, timedOut, err := r.wait("plan", "The Mayor wants another round: "+t.Why+"\n\n"+string(body)+
		"\nRun it: pw plan ok "+r.id+"; or change it: pw plan submit "+r.id+" <file>", MsgPlan, 7*24*time.Hour, "fail")
	if err != nil || timedOut {
		return nil, true, err
	}
	switch reply = strings.TrimSpace(reply); reply {
	case "ok", "":
		return t.Steps, false, nil
	case "stop":
		return nil, true, nil
	}
	// The API checked the steps (pw plan submit); anything else unreadable stops rather than run
	// steps nobody confirmed.
	var d plan.Doc
	if err := yaml.Unmarshal([]byte(reply), &d); err != nil || len(d.Steps) == 0 {
		return nil, true, nil
	}
	return d.Steps, false, nil
}

// wait opens a direction row on the Thread (what: plan, question or runner) and waits for its
// reply (WaitForPerson).
func (r *inv) wait(what, body, msg string, timeout time.Duration, onTimeout string) (string, bool, error) {
	r.waits++
	key := fmt.Sprintf("%s:%s:%d", r.id, what, r.waits)
	if msg == MsgReply {
		msg += key
	}
	cmd := map[string]string{"plan": "pw plan submit " + r.id + " <file>", "question": `pw reply {id} "<text>"`, "runner": "pw up"}[what]
	it := inbox.Item{WaitKey: key, Thread: r.threadID, Kind: inbox.Direction, What: what, Addressee: "session", Subject: "inv:" + r.id,
		Body: runes.Cut(body, 4000, ""), Author: "core", Command: cmd, Message: msg, OnTimeout: onTimeout}
	if what == "question" {
		it.Author = "mayor"
	}
	return r.ask(it, timeout)
}

// ask is WaitForPerson as the unit ask.
func (r *run) ask(it inbox.Item, timeout time.Duration) (reply string, timedOut bool, err error) {
	err = r.unit(Unit{Name: UnitAsk}, func(rec *Rec) error {
		var err error
		reply, timedOut, err = WaitForPerson[string](r.ctx, r.c, it, timeout)
		rec.Labels["ask"], rec.Labels["outcome"] = cmp.Or(it.What, it.Kind), map[bool]string{true: "timed-out", false: "replied"}[timedOut]
		return err
	})
	return reply, timedOut, err
}

func (r *inv) outOfRounds(round, limit int) string {
	if round >= limit {
		return "out-of-rounds"
	}
	spent, err := dbos.RunAsStep(r.ctx, func(ctx context.Context) (float64, error) {
		var usd float64
		err := r.c.Pool.QueryRow(ctx, `select coalesce(sum(cost_usd), 0)::float8 from town.usage where investigation = $1`, r.id).Scan(&usd)
		return usd, err
	}, dbos.WithStepName(fmt.Sprintf("spent:%d", round)))
	if err == nil && spent+r.set.SpentUSD >= r.set.InvestigationUSD {
		return "spend-limit"
	}
	return ""
}

// askMore asks you whether to go on when rounds or spend are used up.
func (r *inv) askMore(why string) (bool, error) {
	text := map[string]string{"out-of-rounds": "This investigation used its judge rounds without an answer.",
		"spend-limit": "This investigation reached limits.investigation_usd without an answer."}[why]
	reply, timedOut, err := r.wait("question", text+" Reply more to give it more rounds, or stop.", MsgReply, r.set.QuestionTimeout, "fail")
	return err == nil && !timedOut && strings.EqualFold(strings.TrimSpace(reply), "more"), err
}

func (r *inv) ruleAnswer() string {
	var parts []string
	for _, s := range r.doc.Steps {
		if res, ok := r.results[s.ID].(map[string]any); ok && r.status[s.ID] == plan.Finished {
			if f, _ := res["finding"].(string); f != "" {
				parts = append(parts, s.ID+": "+f)
			}
		}
	}
	return runes.Cut(strings.Join(parts, "\n"), 4000, "")
}

// answer writes the answer to the investigation and the Thread and, when it asks the overseer for
// an action (approval, merge or direction), opens that row, in one transaction; then the answer goes onto the investigation's knowledge nodes, and what the Mayor
// learned about a playbook into that playbook.
func (r *inv) answer(text, action string, ev []plan.Evidence, by string, learn *plan.Learn) (InvestigationOut, error) {
	var wrote bool
	err := r.unit(Unit{Name: UnitAnswer}, func(rec *Rec) error {
		var err error
		wrote, err = r.answerTx(text, action, ev, by)
		rec.Labels["outcome"], rec.Labels["by"], rec.Labels["playbook"] = "answered", by, r.playbook()
		rec.Measures["round"], rec.Measures["turns"] = float64(r.round), float64(r.turns)
		return err
	})
	if err != nil {
		return InvestigationOut{}, err
	}
	if wrote {
		if err := r.unit(Unit{Name: UnitKnow}, func(rec *Rec) error {
			rec.Labels["know"] = "answer"
			_, err := dbos.RunAsStep(r.ctx, func(ctx context.Context) (bool, error) {
				return true, r.c.AnswerToKnowledge(ctx, r.id, text, by, false)
			}, dbos.WithStepName("answer-knowledge"))
			return err
		}); err != nil {
			return InvestigationOut{}, err
		}
		if learn != nil && learn.None == "" {
			if err := r.unit(Unit{Name: UnitLearn}, func(rec *Rec) error {
				_, err := dbos.RunAsStep(r.ctx, func(ctx context.Context) (bool, error) {
					return true, r.c.learn(ctx, r.id, r.threadID, r.brief.Nodes, learn)
				}, dbos.WithStepName("answer-playbook"))
				return err
			}); err != nil {
				return InvestigationOut{}, err
			}
		}
	}
	return InvestigationOut{Outcome: "answered"}, nil
}

// answerTx is the answer's transaction; false when the investigation had ended already. An answer
// that asks nothing of the overseer opens no row: it is on the Thread, which loses its seen mark.
func (r *inv) answerTx(text, action string, ev []plan.Evidence, by string) (bool, error) {
	return dbos.RunAsTransaction(r.ctx, r.c.F.DS, func(ctx context.Context, tx dbos.Tx) (bool, error) {
		evj, _ := json.Marshal(ev)
		tag, err := tx.Exec(ctx, `update town.investigations set outcome = 'answered', answer = $2, answered_by = $3, closed_at = now()
			where id = $1 and outcome is null`, r.id, text, by)
		if err != nil {
			return false, err
		}
		if n, _ := tag.RowsAffected(); n == 0 {
			return false, nil // ended already (pw answer): the Thread keeps that answer
		}
		if err := abandonParked(ctx, tx, r.id); err != nil {
			return false, err
		}
		quiet := r.watch != "" && len(r.doc.Steps) == 1 && r.c.Town.Roles[r.doc.Steps[0].Role].Quiet
		if _, err := tx.Exec(ctx, `update town.threads set work = 'idle', answer = $2, answered_by = $3,
			details = jsonb_set(details, '{evidence}', $4::jsonb), seen_at = case when $5 then seen_at end,
			seen_by = case when $5 then seen_by end where id = $1`, r.threadID, text, by, evj, quiet); err != nil {
			return false, err
		}
		if quiet || !slices.Contains(inbox.Actions, action) {
			return true, nil // a quiet responder's answer, or one that asks nothing: it is on the Thread
		}
		_, err = inbox.Open(ctx, tx, inbox.Item{WaitKey: r.id + ":answer", Thread: r.threadID, Kind: action, Addressee: "session",
			Subject: "inv:" + r.id, Body: runes.Cut(text, 4000, ""), Author: by, Command: "pw thread seen " + r.threadID})
		return true, err
	}, dbos.WithStepName("answer"))
}

func (r *inv) stop(reason string, err error) (InvestigationOut, error) {
	return r.end("stopped", reason, err)
}

func (r *inv) unanswered(reason string, err error) (InvestigationOut, error) {
	out, err := r.end("unanswered", reason, err)
	out.Outcome = "asked"
	return out, err
}

// end closes the investigation without an answer; the town's work on the Thread goes back to idle.
func (r *inv) end(outcome, reason string, err error) (InvestigationOut, error) {
	if err != nil {
		return InvestigationOut{}, err
	}
	err = r.unit(Unit{Name: UnitAnswer}, func(rec *Rec) error {
		rec.Labels["outcome"], rec.Labels["reason"], rec.Labels["playbook"] = outcome, reason, r.playbook()
		rec.Measures["round"], rec.Measures["turns"] = float64(r.round), float64(r.turns)
		return r.endTx(outcome, reason)
	})
	return InvestigationOut{Outcome: "stopped", Reason: reason}, err
}

// endTx is the end's transaction.
func (r *inv) endTx(outcome, reason string) error {
	_, err := dbos.RunAsTransaction(r.ctx, r.c.F.DS, func(ctx context.Context, tx dbos.Tx) (bool, error) {
		if _, err := tx.Exec(ctx, `update town.investigations set outcome = $2, stop_reason = $3, closed_at = now()
			where id = $1 and outcome is null`, r.id, outcome, reason); err != nil {
			return false, err
		}
		if err := abandonParked(ctx, tx, r.id); err != nil {
			return false, err
		}
		_, err := tx.Exec(ctx, `update town.threads set work = 'idle' where id = $1 and not standing`, r.threadID)
		return true, err
	}, dbos.WithStepName("end"))
	return err
}

// DeadWorkflows returns, of the given workflow ids, those DBOS will not run again, with their status.
func DeadWorkflows(d dbos.Context, ids []string) (map[string]string, error) {
	out := map[string]string{}
	if len(ids) == 0 {
		return out, nil
	}
	ws, err := dbos.ListWorkflows(d, dbos.WithFilterWorkflowIDs(ids...), dbos.WithFilterStatus(dbos.WorkflowStatusError,
		dbos.WorkflowStatusCancelled, dbos.WorkflowStatusMaxRecoveryAttemptsExceeded), dbos.WithFilterLoadInput(false), dbos.WithFilterLoadOutput(false))
	for _, w := range ws {
		out[w.ID] = string(w.Status)
	}
	return out, err
}
