package flow

// intake is the town's one front door: every signal that may lead to work (a probe's findings, pw
// ask, pw thread reinvestigate, an alert, a job's schedule, the Mayor's later look) comes here, and
// work starts nowhere else. intake opens, feeds or closes the Thread and creates the investigations
// rows in one recorded transaction; startWork then starts each as a child workflow with the row's
// id. A crash between the two replays the transaction from its record and starts each exactly
// once, so a row and its workflow exist together (enqueueing inside the transaction is refused
// inside a workflow). A Thread has at most one running investigation: the database's rule
// (investigations_one_running).

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/dbos-inc/dbos-transact-golang/dbos"
	"github.com/jackc/pgx/v5"

	"github.com/asitha-w/pw-town/internal/api/client"
	"github.com/asitha-w/pw-town/internal/inbox"
	"github.com/asitha-w/pw-town/internal/know"
	"github.com/asitha-w/pw-town/internal/plan"
	"github.com/asitha-w/pw-town/internal/runes"
	"github.com/asitha-w/pw-town/internal/watch"
)

// Signal kinds: what intake takes, each a fixed word (also the records' label signal).
const (
	SigFindings      = "findings"      // a probe's run and its output
	SigAsk           = "ask"           // pw ask: a question on the Thread the API opened with it
	SigReinvestigate = "reinvestigate" // pw thread reinvestigate
	SigAlert         = "alert"         // an alert: the Thread of its key, opened or fed
	SigJob           = "job"           // a job's schedule fired
	SigLater         = "later"         // the Mayor's later look, back on the same Thread
)

// Signal is intake's input.
type Signal struct {
	Kind    string   `json:"kind"`
	Thread  string   `json:"thread,omitempty"` // the Thread (all but alert)
	Key     string   `json:"key,omitempty"`    // alert: the Thread's key
	Title   string   `json:"title,omitempty"`  // alert: the Thread's title
	Goal    string   `json:"goal,omitempty"`   // empty: the Thread's title
	By      string   `json:"by,omitempty"`     // investigations.started_by
	Nodes   []string `json:"nodes,omitempty"`
	Job     string   `json:"job,omitempty"`     // job: its name
	Follows string   `json:"follows,omitempty"` // later: the first investigation of the chain it continues
	Uses    []string `json:"uses,omitempty"`    // later: the connections the Thread's work had, all it may use
	After   string   `json:"after,omitempty"`   // later: the investigation whose look it is (pw work stop cancels it)
	Run     *ApplyIn `json:"run,omitempty"`     // findings: the run and its output
}

// JobThread is the id of a job's Thread: one per job, fed by each of its runs.
func JobThread(name string) string { return "th-j-" + name }

// intake takes one signal (its workflow id is set by whoever sends it).
func (c *Core) intake(ctx dbos.Context, sig Signal) (ApplyOut, error) {
	if sig.Kind == SigFindings {
		if sig.Run == nil {
			return ApplyOut{}, errors.New("a findings signal without its run")
		}
		return c.intakeRun(ctx, *sig.Run)
	}
	if c.Hook != nil {
		c.Hook("intake")
	}
	w := &run{c: c, ctx: ctx, wf: WfIntake, threadID: sig.Thread}
	open, err := dbos.RunAsStep(ctx, func(sctx context.Context) (openWork, error) {
		return c.openWork(sctx, sig)
	}, dbos.WithStepName("open"))
	if err != nil {
		return ApplyOut{}, err
	}
	if c.Hook != nil {
		c.Hook("opened")
	}
	var res ApplyOut
	err = w.unit(Unit{Name: UnitSignal}, func(rec *Rec) error {
		var err error
		res, err = dbos.RunAsTransaction(ctx, c.F.DS, func(tctx context.Context, tx dbos.Tx) (ApplyOut, error) {
			return c.signalTx(tctx, tx, sig, open)
		}, dbos.WithStepName("signal"))
		w.threadID = res.Thread
		rec.Labels["signal"], rec.Labels["outcome"] = sig.Kind, res.Outcome
		rec.Measures["investigations"] = float64(len(res.Investigations))
		return err
	})
	if err != nil || res.Outcome != "resumed" {
		if err == nil {
			err = c.startWork(ctx, res.Investigations)
		}
		if err == nil {
			err = c.fileThemes(ctx, res)
		}
		return res, err
	}
	_, err = dbos.RunAsStep(ctx, func(context.Context) (bool, error) {
		return true, c.revive(open.ID)
	}, dbos.WithStepName("resume"))
	return res, err
}

// revive runs a failed work again. DBOS resumes one past its recovery attempts; one that ended in
// an error is terminal, and DBOS runs it again only by a rewind: from its first step that failed
// (or after its last, when it failed between steps), so every step it recorded before stands and
// nothing done or paid for there is done again. A step whose transaction committed is recorded,
// so no write of the town is made twice. A run already going again is left alone.
func (c *Core) revive(id string) error {
	ws, err := dbos.ListWorkflows(c.F.Ctx, dbos.WithFilterWorkflowIDs(id), dbos.WithFilterLoadInput(false), dbos.WithFilterLoadOutput(false))
	if err != nil || len(ws) != 1 {
		return err
	}
	switch ws[0].Status {
	case dbos.WorkflowStatusMaxRecoveryAttemptsExceeded:
		_, err = dbos.ResumeWorkflow[InvestigationOut](c.F.Ctx, id, dbos.WithResumeQueue(QueueCore))
		return err
	case dbos.WorkflowStatusError:
	default:
		return nil
	}
	steps, err := dbos.GetWorkflowSteps(c.F.Ctx, id, dbos.WithStepsLoadOutput(false))
	if err != nil {
		return err
	}
	cut := 0
	for _, s := range steps {
		if s.Error != nil {
			cut = s.StepID
			break
		}
		cut = s.StepID + 1
	}
	_, err = dbos.RewindWorkflow[InvestigationOut](c.F.Ctx, id, dbos.WithRewindStartStep(uint(cut)), dbos.WithRewindQueue(QueueCore))
	return err
}

// openWork is the Thread's running investigation, if it has one, and its DBOS status when DBOS will
// not run it again.
type openWork struct {
	ID, Status string
}

func (c *Core) openWork(ctx context.Context, sig Signal) (openWork, error) {
	var o openWork
	err := c.Pool.QueryRow(ctx, `select i.id from town.investigations i join town.threads t on t.id = i.thread_id
		where (t.id = $1 or t.key = $2) and i.outcome is null`, sig.Thread, sig.Key).Scan(&o.ID)
	if errors.Is(err, pgx.ErrNoRows) {
		return o, nil
	}
	if err != nil {
		return o, err
	}
	dead, err := DeadWorkflows(c.F.Ctx, []string{o.ID})
	o.Status = dead[o.ID]
	return o, err
}

// signalTx is a signal's transaction: the Thread (an alert's opened or fed, a job's made once), then
// a new investigation unless one runs. An open one whose workflow DBOS will not run again would
// hold the Thread for good (pw doctor names it: investigation-dead): one that failed is resumed
// from its record by pw thread reinvestigate, so nothing it already did or paid for is done again,
// and holds the Thread as running for every other signal; one that was cancelled ends here and a
// new one starts. Outcome: started, running, resumed or no-thread.
func (c *Core) signalTx(ctx context.Context, tx dbos.Tx, sig Signal, open openWork) (ApplyOut, error) {
	res := ApplyOut{OK: true, Thread: sig.Thread}
	nodes := sig.Nodes
	if nodes == nil {
		nodes = []string{}
	}
	var err error
	switch sig.Kind {
	case SigAlert:
		var opened bool
		var id string
		if id, err = inbox.ThreadID(ctx, tx, sig.Key, sig.Title, ""); err != nil {
			return res, err
		}
		err = tx.QueryRow(ctx, `insert into town.threads (id, key, title, source, nodes, findings) values ($1, $2, $3, 'alert', $4, 1)
			on conflict (key) do update set findings = town.threads.findings + 1, last_seen_at = now(), `+backLive("town.threads.")+`
			returning id, (xmax = 0)`, id, sig.Key, runes.Cut(sig.Title, 120, ""), nodes).Scan(&res.Thread, &opened)
		if opened {
			res.Opened = []string{res.Thread}
		}
	case SigAsk: // the API opened its thread in the transaction that sent it
		res.Opened = []string{sig.Thread}
	case SigJob:
		_, err = tx.Exec(ctx, `insert into town.threads (id, key, title, source, standing, theme, theme_by)
			values ($1, 'job/' || $2, 'Job ' || $2, 'job', true, 'Town', 'town')
			on conflict (id) do update set last_seen_at = now()`, sig.Thread, sig.Job)
	}
	if err != nil {
		return res, err
	}
	if sig.Kind == SigLater && sig.After != "" { // a look cancelled (pw work stop) starts nothing
		var still bool
		err := tx.QueryRow(ctx, `select stop_reason = 'later' from town.investigations where id = $1 for update`, sig.After).Scan(&still)
		if errors.Is(err, pgx.ErrNoRows) || err == nil && !still {
			res.Outcome = "cancelled"
			return res, nil
		}
		if err != nil {
			return res, err
		}
	}
	switch open.Status {
	case "":
		if open.ID == "" {
			break
		}
		// open read it outside this transaction: it may have ended since, so look again under its lock
		var running bool
		err := tx.QueryRow(ctx, `select outcome is null from town.investigations where id = $1 for update`, open.ID).Scan(&running)
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return res, err
		}
		if running {
			res.Outcome = "running"
			return res, nil
		}
	case string(dbos.WorkflowStatusCancelled):
		if _, err := tx.Exec(ctx, `update town.investigations set outcome = 'stopped', stop_reason = 'cancelled', closed_at = now()
			where id = $1`, open.ID); err != nil {
			return res, err
		}
	default:
		if sig.Kind != SigReinvestigate { // only the overseer revives a failed run; for the rest it holds the Thread
			res.Outcome = "running"
			return res, nil
		}
		res.Outcome, res.Investigations = "resumed", []Investigation{{ID: open.ID, Thread: res.Thread}}
		return res, nil
	}
	var route any
	if sig.Kind == SigJob {
		route = plan.RouteResponder // the job's goal is its one step, worked as its role
	}
	inv := Investigation{ID: inbox.NewID("ik")[:7], Thread: res.Thread}
	tag, err := tx.Exec(ctx, `insert into town.investigations (id, thread_id, started_by, goal, nodes, route, follows, uses)
		select $1, t.id, $3, coalesce(nullif($4, ''), (select goal from town.investigations where id = nullif($7, '')), t.title),
			t.nodes || $5::text[], $6, nullif($7, ''), $8 from town.threads t where t.id = $2
		on conflict do nothing`, inv.ID, res.Thread, sig.By, runes.Cut(sig.Goal, 4000, ""), nodes, route, sig.Follows, sig.Uses)
	if err != nil {
		return res, err
	}
	if n, _ := tag.RowsAffected(); n == 0 {
		res.Outcome = "running" // another got there first (the one-running rule), or no Thread
		if tx.QueryRow(ctx, `select id from town.threads where id = $1`, res.Thread).Scan(new(string)) != nil {
			res.Outcome = "no-thread"
		}
		return res, nil
	}
	_, err = tx.Exec(ctx, `update town.threads set investigation = $2 where id = $1`, res.Thread, inv.ID)
	res.Outcome, res.Investigations = "started", []Investigation{inv}
	return res, err
}

// startWork starts the investigations intake created, each as a child workflow with its row's id:
// the one place work starts.
func (c *Core) startWork(ctx dbos.Context, invs []Investigation) error {
	for _, inv := range invs {
		if _, err := dbos.RunWorkflow(ctx, c.investigation, InvestigationIn{ID: inv.ID, Thread: inv.Thread}, dbos.WithWorkflowID(inv.ID),
			dbos.WithQueue(c.F.Queues[QueueCore]), dbos.WithWorkflowAttributes(attrs(WfWork, inv.Thread, nil))); err != nil {
			return err
		}
	}
	return nil
}

// Send hands intake a signal from outside a workflow (the API), in the caller's transaction: the
// signal and what the transaction wrote (pw ask: the Thread) commit together or not at all. It
// returns intake's workflow id, for Await after the commit.
func (c *Core) Send(tx pgx.Tx, sig Signal) (string, error) {
	id := "intake-" + strings.ToLower(inbox.NewID(""))
	_, err := dbos.Enqueue[ApplyOut](c.F.Ctx, QueueCore, WfIntake, sig, dbos.WithEnqueueWorkflowID(id), dbos.WithEnqueueTransaction(tx),
		dbos.WithEnqueueAttributes(attrs(WfIntake, sig.Thread, map[string]any{"signal": sig.Kind})))
	return id, err
}

// AwaitIntake is how long Await waits for intake on the core queue.
var AwaitIntake = time.Minute

// Await waits for an intake Send started and returns the investigation it started or resumed:
// ErrRunning when the Thread has one running, ErrNoThread when there is no such Thread, ErrQueued when
// intake has not run within AwaitIntake (the signal is committed: the work starts when it does).
func (c *Core) Await(id string) (string, error) {
	h, err := dbos.RetrieveWorkflow[ApplyOut](c.F.Ctx, id)
	if err != nil {
		return "", err
	}
	out, err := h.GetResult(dbos.WithHandleTimeout(AwaitIntake))
	switch {
	case errors.Is(err, dbos.ErrTimeout):
		return "", ErrQueued
	case err != nil:
		return "", err
	case out.Outcome == "running":
		return "", ErrRunning
	case len(out.Investigations) == 0:
		return "", ErrNoThread
	}
	return out.Investigations[0].ID, nil
}

// Errors of Await.
var (
	ErrRunning  = fmt.Errorf("the thread already has a running investigation")
	ErrNoThread = fmt.Errorf("no such thread")
	ErrQueued   = fmt.Errorf("queued: the core starts the investigation when it takes the signal")
)

// intakeRun is intake for a probe's run: it parses the output and records it. A trial only
// reports to its defs row. A tick writes watch_state and the watch's Threads in one transaction,
// which also creates the responder's investigations rows; startWork starts them. A failed run
// changes no Thread.
func (c *Core) intakeRun(ctx dbos.Context, in ApplyIn) (ApplyOut, error) {
	w := &run{c: c, ctx: ctx, wf: WfIntake, threadID: WatchThread(in.Name), watch: in.Name}
	var res ApplyOut
	var findings []watch.Finding
	var lines []client.KnowLine
	s, err := watch.Parse(in.Body)
	if err == nil {
		switch {
		case in.Out.Error != "":
			err = errors.New(in.Out.Error)
		case s.Output == "knowledge":
			lines, err = s.KnowLines([]byte(in.Out.Output), in.Out.ExitCode)
		default:
			findings, err = s.Findings([]byte(in.Out.Output), in.Out.ExitCode)
		}
	}
	res.OK, res.Findings = err == nil, len(findings)+len(lines)
	if err == nil && len(lines) > 0 && in.Kind != "trial" {
		// output: knowledge: the run's lines in one transaction of their own, before the
		// apply below records the run; a refused line fails the run and writes nothing of it.
		var why string
		if serr := w.unit(Unit{Name: UnitKnow}, func(rec *Rec) error {
			var err error
			why, err = dbos.RunAsStep(ctx, func(sctx context.Context) (string, error) {
				err := pgx.BeginFunc(sctx, c.Pool, func(tx pgx.Tx) error { return know.Apply(sctx, tx, "producer:"+in.Name, in.Run, lines) })
				if err != nil {
					return err.Error(), nil
				}
				return "", nil
			}, dbos.WithStepName("knowledge"))
			rec.Labels["know"], rec.Labels["outcome"], rec.Measures["lines"] = "write", map[bool]string{true: "ok", false: "refused"}[why == ""], float64(len(lines))
			return err
		}); serr != nil {
			return res, serr
		}
		if why != "" {
			res.OK, err = false, errors.New("knowledge: "+why)
		}
	}
	if err != nil {
		res.Error = runes.Cut(err.Error()+tail(in.Out.Stderr), 2000, "")
	}
	// A run recorded before Threads were named so has its unit's record step as telemetry:cases:N
	// (DBOS checks a replayed step's name): it replays under that name; a new run takes the patch.
	u := Unit{Name: UnitThreads}
	if patched, perr := dbos.Patch(ctx, "threads"); perr != nil {
		return res, perr
	} else if !patched {
		u.Name = "cases"
	}
	err = w.unit(u, func(rec *Rec) error {
		var err error
		res, err = c.applyTx(ctx, in, s, findings, res)
		rec.Labels["run"], rec.Labels["outcome"] = in.Kind, map[bool]string{true: "ok", false: "failed"}[res.OK]
		if in.Out.Waiting != "" {
			rec.Labels["outcome"] = "waiting"
		}
		for k, v := range map[string]int{"findings": res.Findings, "new": res.New, "refreshed": res.Refreshed, "resolved": res.Resolved,
			"investigations": len(res.Investigations)} {
			rec.Measures[k] = float64(v)
		}
		return err
	})
	if err != nil {
		return res, err
	}
	if c.Hook != nil {
		c.Hook("applied")
	}
	if err := c.startWork(ctx, res.Investigations); err != nil {
		return res, err
	}
	return res, c.fileThemes(ctx, res)
}
