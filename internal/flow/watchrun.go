package flow

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/dbos-inc/dbos-transact-golang/dbos"
	"github.com/jackc/pgx/v5"

	"github.com/asitha-w/pw-town/internal/api/client"
	"github.com/asitha-w/pw-town/internal/inbox"
	"github.com/asitha-w/pw-town/internal/know"
	"github.com/asitha-w/pw-town/internal/runes"
	"github.com/asitha-w/pw-town/internal/watch"
)

// WatchTickIn starts one run of a watch: kind tick runs the active version, kind trial the given
// (proposed) one.
type WatchTickIn struct {
	Name    string `json:"name"`
	Kind    string `json:"kind"`              // tick | trial
	Version int    `json:"version,omitempty"` // trial: the version to try
}

// WatchRunIn is the runner's script input. The body is not a secret; the task token is never
// here: the runner claims it from the core (POST /v1/tasks/<task>/claim).
type WatchRunIn struct {
	Name        string   `json:"name"`
	Version     int      `json:"version"`
	Kind        string   `json:"kind"`
	Body        string   `json:"body"`
	Lang        string   `json:"lang"`
	TimeoutS    int      `json:"timeout_s"`
	MaxOutput   int      `json:"max_output"`
	Connections []string `json:"connections"` // the connections its header names: checked before it runs
	// Since is when the watch was first approved (a trial: now), as RFC 3339: the baseline a
	// script may count from, so what was there before the watch existed is not its finding.
	Since string `json:"since,omitempty"`
}

// WatchRunOut is what a run returns: raw output, for the core to parse. Waiting names a connection
// that did not reach its system, after its repair if it has one: the script was not run.
type WatchRunOut struct {
	OK       bool   `json:"ok"`
	ExitCode int    `json:"exit_code"`
	Output   string `json:"output"`
	Stderr   string `json:"stderr,omitempty"`
	Error    string `json:"error,omitempty"`
	Waiting  string `json:"waiting,omitempty"`
}

// ApplyIn is intake's input: the run and its output.
type ApplyIn struct {
	Name    string      `json:"name"`
	Version int         `json:"version"`
	Kind    string      `json:"kind"`
	Run     string      `json:"run"`
	Body    string      `json:"body"`
	Out     WatchRunOut `json:"out"`
}

// KeepRuns is how many runs of each watch the history keeps.
const KeepRuns = 20

// WatchCaseKey starts the key of a watch's own Case: standing, one per watch, where its runs are.
const WatchCaseKey = "watch/"

// WatchCase is the id of a watch's own Case (recordRun makes it), the Case of its schedule, probe,
// script and intake workflows.
func WatchCase(name string) string { return "cs-w-" + name }

// recordRun adds a run to the watch's history, drops what is older than the newest KeepRuns, and
// says on the watch's own Case how the run went. The Case's words are built here from counts.
func recordRun(ctx context.Context, tx dbos.Tx, in ApplyIn, out ApplyOut) error {
	if _, err := tx.Exec(ctx, `insert into town.watch_runs (id, name, version, kind, ok, findings, opened, resolved, error, output)
		values ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10) on conflict (id) do nothing`,
		in.Run, in.Name, in.Version, in.Kind, out.OK, out.Findings, out.New, out.Resolved, nilIfEmpty(out.Error),
		runes.Cut(in.Out.Output, 4000, "\n… (cut)")); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `delete from town.watch_runs where name = $1 and id not in
		(select id from town.watch_runs where name = $1 order by at desc limit $2)`, in.Name, KeepRuns); err != nil {
		return err
	}
	last := fmt.Sprintf("last run (%s): ok, %d found, %d opened, %d resolved", in.Kind, out.Findings, out.New, out.Resolved)
	if !out.OK {
		last = fmt.Sprintf("last run (%s): failed", in.Kind)
	}
	_, err := tx.Exec(ctx, `insert into town.cases (id, key, title, source, standing, summary, findings)
		values ('cs-w-' || $1, $2 || $1, 'Watch ' || $1, 'watch', true, $3, $4)
		on conflict (id) do update set summary = excluded.summary, findings = town.cases.findings + excluded.findings, last_seen_at = now()`,
		in.Name, WatchCaseKey, last, out.Findings)
	return err
}

// ApplyOut is what applying a run changed.
type ApplyOut struct {
	OK        bool   `json:"ok"`
	Findings  int    `json:"findings"`
	Error     string `json:"error,omitempty"`
	New       int    `json:"new"`
	Refreshed int    `json:"refreshed"`
	Resolved  int    `json:"resolved"`
	Asked     bool   `json:"asked,omitempty"` // an inbox row was opened (approval or advice)
	// Investigations are the responder runs the transaction created, started after it.
	Investigations []Investigation `json:"investigations,omitempty"`
}

type watchDef struct {
	Since   time.Time  `json:"since"`
	Version int        `json:"version"`
	Body    string     `json:"body"`
	Spec    watch.Spec `json:"spec"`
}

// StartWatch starts a probe (a trial, or a tick by hand) on the core queue; it returns its
// workflow id.
func (c *Core) StartWatch(in WatchTickIn) (string, error) {
	id := fmt.Sprintf("watch-%s-%s.%s", in.Name, in.Kind, strings.ToLower(inbox.NewID("")))
	_, err := dbos.RunWorkflow(c.F.Ctx, c.probe, in, dbos.WithWorkflowID(id), dbos.WithQueue(c.F.Queues[QueueCore]),
		dbos.WithWorkflowAttributes(attrs(WfProbe, WatchCase(in.Name), map[string]any{"watch": in.Name, "run": in.Kind})))
	return id, err
}

// probe is one run of a watch that StartWatch started.
func (c *Core) probe(ctx dbos.Context, in WatchTickIn) (string, error) {
	return c.runWatch(&run{c: c, ctx: ctx, wf: WfProbe, caseID: WatchCase(in.Name), watch: in.Name}, in)
}

// AwaitWatch waits up to wait for a probe workflow; true when it has finished.
func (c *Core) AwaitWatch(id string, wait time.Duration) (bool, error) {
	h, err := dbos.RetrieveWorkflow[string](c.F.Ctx, id)
	if err != nil {
		return false, ErrNoWorkflow
	}
	_, err = h.GetResult(dbos.WithHandleTimeout(max(wait, time.Millisecond)))
	if errors.Is(err, dbos.ErrTimeout) {
		return false, nil
	}
	return err == nil, err
}

// runWatch (the body of probe and of a schedule's tick) loads the version to run, then, as the unit
// script, mints the run's task, enqueues the script workflow on the watches queue (one at a time
// per watch: partition = name; trials before ticks) and waits; it applies the output in the child
// workflow intake. It returns the script's workflow id.
func (c *Core) runWatch(w *run, in WatchTickIn) (string, error) {
	ctx := w.ctx
	def, err := dbos.RunAsStep(ctx, func(sctx context.Context) (watchDef, error) {
		var d watchDef
		q := `select version, body from town.defs where kind = 'watch' and name = $1 and state = 'active'`
		args := []any{in.Name}
		if in.Kind == "trial" {
			q, args = `select version, body from town.defs where kind = 'watch' and name = $1 and version = $2`, []any{in.Name, in.Version}
		}
		if err := c.Pool.QueryRow(sctx, q, args...).Scan(&d.Version, &d.Body); err != nil {
			return d, nil // nothing to run: retired or paused since the tick was scheduled
		}
		s, err := watch.Parse(d.Body)
		if err != nil {
			return d, err
		}
		d.Spec = *s
		if err := c.Pool.QueryRow(sctx, `select coalesce(min(approved_at), now()) from town.defs where kind = 'watch' and name = $1`,
			in.Name).Scan(&d.Since); err != nil {
			return d, err
		}
		if in.Kind == "tick" { // in backoff, or the town is stopped (pw stop): this tick is skipped
			var waiting bool
			err := c.Pool.QueryRow(sctx, `select exists (select 1 from town.settings where key = 'stopped') or coalesce((select
				last_run_at + make_interval(secs => delay_s) > now() from town.watch_state where name = $1 and delay_s > 0), false)`, in.Name).Scan(&waiting)
			if err == nil && waiting {
				return watchDef{}, nil
			}
		}
		return d, nil
	}, dbos.WithStepName("load"))
	if err != nil || def.Version == 0 {
		return "", err
	}
	var id string
	var out WatchRunOut
	err = w.unit(Unit{Name: UnitScript}, func(rec *Rec) error {
		var err error
		id, out, err = c.script(ctx, in, def)
		rec.Child, rec.Labels["run"] = id, in.Kind
		rec.Labels["outcome"] = map[bool]string{true: "ok", false: "failed"}[out.OK]
		if out.Waiting != "" {
			rec.Labels["outcome"] = "waiting"
		}
		return err
	})
	if err != nil {
		return id, err
	}
	ah, err := dbos.RunWorkflow(ctx, c.intake, ApplyIn{Name: in.Name, Version: def.Version, Kind: in.Kind, Run: id,
		Body: def.Body, Out: out}, dbos.WithWorkflowID(id+".apply"), dbos.WithQueue(c.F.Queues[QueueCore]),
		dbos.WithWorkflowAttributes(attrs(WfIntake, WatchCase(in.Name), map[string]any{"watch": in.Name, "run": in.Kind})))
	if err != nil {
		return id, err
	}
	_, err = ah.GetResult()
	return id, err
}

// script mints a run's id and task, enqueues its script workflow, waits for it and ends its task.
// A run that did not finish (no runner took it, or it was cancelled) is cancelled, so it never
// runs later, and fails.
func (c *Core) script(ctx dbos.Context, in WatchTickIn, def watchDef) (string, WatchRunOut, error) {
	var out WatchRunOut
	run, err := dbos.RunAsStep(ctx, func(context.Context) (string, error) {
		return fmt.Sprintf("watch-%s-%s", in.Name, strings.ToLower(inbox.NewID(""))), nil
	}, dbos.WithStepName("id"))
	if err != nil {
		return "", out, err
	}
	timeout := def.Spec.Timeout
	if _, err := dbos.RunAsStep(ctx, func(sctx context.Context) (bool, error) {
		scope, _ := json.Marshal(map[string]any{"connections": c.watchConnections(def.Spec)})
		_, err := c.Pool.Exec(sctx, `insert into town.tasks (id, kind, queue, token_hash, scope, expires_at)
			values ($1, 'watch', $2, '', $3, now() + $4::interval) on conflict (id) do nothing`,
			run, QueueWatches, scope, (timeout + 2*time.Minute).String())
		return true, err
	}, dbos.WithStepName("task")); err != nil {
		return run, out, err
	}
	prio := 2
	if in.Kind == "trial" {
		prio = 1
	}
	rin := WatchRunIn{Name: in.Name, Version: def.Version, Kind: in.Kind, Body: def.Body, Lang: def.Spec.Lang,
		TimeoutS: int(timeout / time.Second), MaxOutput: def.Spec.MaxOutput, Connections: def.Spec.Connections,
		Since: def.Since.UTC().Format(time.RFC3339)}
	h, err := dbos.Enqueue[WatchRunOut](ctx, QueueWatches, WfScript, rin, dbos.WithEnqueueWorkflowID(run),
		dbos.WithEnqueueQueuePartitionKey(in.Name), dbos.WithEnqueuePriority(uint(prio)), dbos.WithEnqueueTimeout(timeout+10*time.Minute),
		dbos.WithEnqueueAttributes(attrs(WfScript, WatchCase(in.Name), map[string]any{"watch": in.Name, "run": in.Kind})))
	if err == nil {
		out, err = h.GetResult(dbos.WithHandleTimeout(timeout + 10*time.Minute))
	}
	if err != nil {
		if _, cerr := dbos.RunAsStep(ctx, func(context.Context) (string, error) {
			return "", dbos.CancelWorkflow(c.F.Ctx, run)
		}, dbos.WithStepName("cancel")); cerr != nil {
			return run, out, cerr
		}
		out = WatchRunOut{ExitCode: -1, Error: "the run did not finish: " + err.Error()}
	}
	_, err = dbos.RunAsStep(ctx, func(sctx context.Context) (bool, error) {
		state := map[bool]string{true: "done", false: "failed"}[out.OK]
		_, err := c.Pool.Exec(sctx, `update town.tasks set state = $2, ended_at = now(), expires_at = now() where id = $1`, run, state)
		return true, err
	}, dbos.WithStepName("end"))
	return run, out, err
}

// watchConnections are the connections a watch uses: those its header names, else every one of the town.
func (c *Core) watchConnections(s watch.Spec) []string {
	if len(s.Connections) > 0 {
		return s.Connections
	}
	var out []string
	for n := range c.Town.Connections {
		out = append(out, n)
	}
	slices.Sort(out)
	return out
}

// intake parses a run's output and records it. A trial only reports to its defs row. A tick
// writes watch_state and the watch's Cases in one transaction, which also creates the responder's
// investigations rows; they start right after as child workflows with those ids, so a crash between
// the two replays the recorded transaction and starts each exactly once (enqueueing inside the
// transaction is refused inside a workflow). A failed run changes no Case.
func (c *Core) intake(ctx dbos.Context, in ApplyIn) (ApplyOut, error) {
	w := &run{c: c, ctx: ctx, wf: WfIntake, caseID: WatchCase(in.Name), watch: in.Name}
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
	err = w.unit(Unit{Name: UnitCases}, func(rec *Rec) error {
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
	for _, inv := range res.Investigations {
		if _, err := dbos.RunWorkflow(ctx, c.investigation, InvestigationIn{ID: inv.ID, Case: inv.Case}, dbos.WithWorkflowID(inv.ID),
			dbos.WithQueue(c.F.Queues[QueueCore]), dbos.WithWorkflowAttributes(attrs(WfWork, inv.Case, nil))); err != nil {
			return res, err
		}
	}
	return res, nil
}

// applyTx records a run in one transaction: a trial on its defs row; a tick in watch_state and the
// watch's Cases, with the responder's investigations rows.
func (c *Core) applyTx(ctx dbos.Context, in ApplyIn, s *watch.Spec, findings []watch.Finding, res ApplyOut) (ApplyOut, error) {
	return dbos.RunAsTransaction(ctx, c.F.DS, func(tctx context.Context, tx dbos.Tx) (ApplyOut, error) {
		if in.Kind == "trial" {
			if err := recordRun(tctx, tx, in, res); err != nil {
				return res, err
			}
			trial, _ := json.Marshal(map[string]any{"run": in.Run, "ok": res.OK, "findings": res.Findings,
				"output": runes.Cut(in.Out.Output, 4000, ""), "error": nilIfEmpty(res.Error), "at": time.Now().UTC()})
			if _, err := tx.Exec(tctx, `update town.defs set trial = $3 where kind = 'watch' and name = $1 and version = $2`, in.Name, in.Version, trial); err != nil {
				return res, err
			}
			var proposed bool
			_ = tx.QueryRow(tctx, `select state = 'proposed' from town.defs where kind = 'watch' and name = $1 and version = $2`, in.Name, in.Version).Scan(&proposed)
			if !res.OK || !proposed {
				return res, nil // a failed trial asks nobody: the Mayor fixes the script first
			}
			subject := fmt.Sprintf("def:watch/%s@%d", in.Name, in.Version)
			_, err := inbox.Open(tctx, tx, inbox.Item{WaitKey: subject, Case: "cs-health", Kind: "approval", Addressee: "overseer",
				Subject: subject, Body: approvalBody(s, res, in.Out.Output), Author: "core", Command: "pw watch approve " + in.Name})
			res.Asked = err == nil
			return res, err
		}
		if in.Out.Waiting != "" {
			// the script did not run: the watch is not failing, so its backoff does not move
			if err := recordRun(tctx, tx, in, res); err != nil {
				return res, err
			}
			_, err := tx.Exec(tctx, `insert into town.watch_state (name, version, last_run, last_run_at, last_ok, last_error, waiting_on)
				values ($1, $2, $3, now(), false, $4, $5)
				on conflict (name) do update set version = excluded.version, last_run = excluded.last_run, last_run_at = now(),
					last_ok = false, last_error = excluded.last_error, waiting_on = excluded.waiting_on`,
				in.Name, in.Version, in.Run, res.Error, in.Out.Waiting)
			return res, err
		}
		out := res
		if res.OK && s.Output == "cases" {
			if err := c.applyCases(tctx, tx, in.Name, s, findings, &out); err != nil {
				return out, err
			}
		}
		if err := recordRun(tctx, tx, in, out); err != nil {
			return out, err
		}
		_, err := tx.Exec(tctx, `insert into town.watch_state (name, version, last_run, last_run_at, last_ok, last_error, last_output, failures, live_cases)
			values ($1, $2, $3, now(), $4, $5, $6, case when $4 then 0 else 1 end,
				(select count(*) from town.cases where watch = $1 and not standing and gone_at is null))
			on conflict (name) do update set version = excluded.version, last_run = excluded.last_run, last_run_at = now(),
				last_ok = excluded.last_ok, last_error = excluded.last_error, last_output = excluded.last_output, waiting_on = null,
				failures = case when excluded.last_ok then 0 else town.watch_state.failures + 1 end, live_cases = excluded.live_cases`,
			in.Name, in.Version, in.Run, res.OK, nilIfEmpty(res.Error), runes.Cut(in.Out.Output, 4000, ""))
		if err != nil {
			return out, err
		}
		every := time.Minute
		if s != nil {
			every = s.Every
		}
		var failures int
		if err := tx.QueryRow(tctx, `select failures from town.watch_state where name = $1`, in.Name).Scan(&failures); err != nil {
			return out, err
		}
		if _, err := tx.Exec(tctx, `update town.watch_state set delay_s = $2 where name = $1`, in.Name, int(Backoff(every, failures)/time.Second)); err != nil {
			return out, err
		}
		if failures == 3 { // one advice per version (wait key), not one per failure
			_, err = inbox.Open(tctx, tx, inbox.Item{WaitKey: fmt.Sprintf("backoff:%s:%d", in.Name, in.Version), Case: "cs-health",
				Kind: "advice", Addressee: "session", Subject: "def:" + in.Name, Author: "core",
				Body:    fmt.Sprintf("3 failed runs in a row; the next tick waits %s. Last error: %s", Backoff(every, failures), res.Error),
				Command: "pw watch show " + in.Name})
			out.Asked = err == nil
		}
		return out, err
	}, dbos.WithStepName("apply"))
}

// applyCases opens and feeds the watch's Cases and marks gone the ones whose key the run no longer
// printed (watch.Plan), and creates the responder's investigations for the Cases it opens. A gone
// Case whose key is printed again is live again and loses its seen mark.
func (c *Core) applyCases(ctx context.Context, tx dbos.Tx, name string, s *watch.Spec, findings []watch.Finding, out *ApplyOut) error {
	rows, err := tx.Query(ctx, `select id, key, gone_at is not null, grouped is not null from town.cases
		where watch = $1 and not standing`, name)
	if err != nil {
		return err
	}
	var open []watch.Case
	for rows.Next() {
		var t watch.Case
		if err := rows.Scan(&t.ID, &t.Key, &t.Gone, &t.Flood); err != nil {
			rows.Close()
			return err
		}
		open = append(open, t)
	}
	rows.Close()
	ch := watch.Plan(open, findings, true, c.Town.Cases.Flood)
	for id, f := range ch.Feed {
		if _, err := tx.Exec(ctx, `update town.cases set findings = findings + 1, last_seen_at = now(), summary = $2,
			details = case when $3::jsonb is null then details else $3::jsonb || jsonb_build_object('_state', details->'_state') end,
			`+backLive("")+` where id = $1`,
			id, runes.Cut(f.Summary, 300, ""), nullJSON(f.Details)); err != nil {
			return err
		}
		out.Refreshed++
		if err := c.react(ctx, tx, name, s, id, f, false, out); err != nil {
			return err
		}
	}
	for _, id := range append(ch.Gone, ch.EndFlood) {
		if id == "" {
			continue
		}
		if _, err := tx.Exec(ctx, `update town.cases set gone_at = now() where id = $1`, id); err != nil {
			return err
		}
		out.Resolved++
	}
	if ch.Flood != nil {
		keys := ch.Flood[:min(len(ch.Flood), 50)]
		details, _ := json.Marshal(map[string]any{"keys": keys})
		title := fmt.Sprintf("%s: %d findings at once", name, len(ch.Flood))
		if ch.FloodCase != "" {
			_, err := tx.Exec(ctx, `update town.cases set findings = findings + 1, grouped = $2, last_seen_at = now(),
				summary = $3, details = $4 where id = $1`, ch.FloodCase, len(ch.Flood), title, details)
			if err != nil {
				return err
			}
			out.Refreshed++
		} else {
			f := watch.Finding{Key: name + "/flood", Summary: title, Details: details}
			if err := c.openCase(ctx, tx, name, s, f, len(ch.Flood), out); err != nil {
				return err
			}
		}
	}
	for _, f := range ch.New {
		if err := c.openCase(ctx, tx, name, s, f, 0, out); err != nil {
			return err
		}
	}
	return nil
}

// backLive is the SET clause that makes a Case live, its columns read through prefix: a gone one
// coming back also loses its seen mark (an update reads gone_at as it was before).
func backLive(prefix string) string {
	return strings.NewReplacer("%", prefix).Replace(`seen_at = case when %gone_at is null then %seen_at end,
		seen_by = case when %gone_at is null then %seen_by end, gone_at = null`)
}

// openCase opens a Case for a finding, or feeds the one with its key that another source opened
// (one Case per key). Only a Case it opens gets the watch's responder.
func (c *Core) openCase(ctx context.Context, tx dbos.Tx, name string, s *watch.Spec, f watch.Finding, grouped int, out *ApplyOut) error {
	nodes := f.Nodes
	if nodes == nil {
		nodes = []string{}
	}
	var g any
	if grouped > 0 {
		g = grouped
	}
	var id string
	var inserted bool
	err := tx.QueryRow(ctx, `insert into town.cases (id, key, title, source, watch, summary, details, nodes, findings, grouped)
		values ($1, $2, $3, 'watch', $4, $5, coalesce($6::jsonb, '{}'), $7, 1, $8)
		on conflict (key) do update set findings = town.cases.findings + 1, last_seen_at = now(),
			summary = excluded.summary, `+backLive("town.cases.")+`
		returning id, (xmax = 0)`,
		inbox.NewID("cs-"), f.Key, runes.Cut(f.Summary, 120, ""), name, runes.Cut(f.Summary, 300, ""), nullJSON(f.Details), nodes, g).Scan(&id, &inserted)
	if err != nil {
		return err
	}
	if !inserted {
		out.Refreshed++
		return nil
	}
	out.New++
	return c.react(ctx, tx, name, s, id, f, true, out)
}

// react is what a finding asks for beyond feeding its Case. A new Case, or a finding whose state
// has changed, takes the Case's seen mark away. A notice goes to the overseer, once per state.
// The watch's responder starts for a new Case, and again when the finding's state has changed
// since the last run, while no investigation of the Case is running and the watch's
// passes are not used up; after the last pass the overseer is told once.
func (c *Core) react(ctx context.Context, tx dbos.Tx, name string, s *watch.Spec, caseID string, f watch.Finding, isNew bool, out *ApplyOut) error {
	var prev string
	var passes int
	var running bool
	if err := tx.QueryRow(ctx, `select coalesce(details->>'_state', ''), (select count(*) from town.investigations where case_id = $1 and started_by = $2),
		exists(select 1 from town.investigations where case_id = $1 and outcome is null) from town.cases where id = $1`,
		caseID, "watch:"+name).Scan(&prev, &passes, &running); err != nil {
		return err
	}
	if running {
		return nil // the change is looked at again at the next run
	}
	changed := isNew || (f.State != "" && f.State != prev)
	if !changed {
		return nil
	}
	if _, err := tx.Exec(ctx, `update town.cases set details = jsonb_set(details, '{_state}', to_jsonb($2::text)),
		seen_at = null, seen_by = null where id = $1`, caseID, f.State); err != nil {
		return err
	}
	tell := func(key, text string) error {
		_, err := inbox.Open(ctx, tx, inbox.Item{WaitKey: "notice:" + caseID + ":" + key, Case: caseID, Kind: "answer", Addressee: "session",
			Subject: "notice:" + name, Body: text, Author: "core", Command: "pw inbox done {id}"})
		return err
	}
	if f.Notify != "" {
		if err := tell(f.State, f.Notify); err != nil {
			return err
		}
	}
	if s.Respond == "" || (f.Respond != nil && !*f.Respond) {
		return nil // opens only, or this state needs no worker
	}
	if passes >= max(s.Passes, 1) {
		if isNew {
			return nil
		}
		return tell("passes", fmt.Sprintf("%s\nStill %q after %d passes of the watch's worker. It is yours now.", f.Summary, f.State, passes))
	}
	nodes := f.Nodes
	if nodes == nil {
		nodes = []string{}
	}
	inv := Investigation{ID: inbox.NewID("ik"), Case: caseID}
	inv.ID = inv.ID[:7]
	if _, err := tx.Exec(ctx, `insert into town.investigations (id, case_id, started_by, goal, nodes, route) values ($1, $2, $3, $4, $5, 'responder')`,
		inv.ID, caseID, "watch:"+name, s.Respond, nodes); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `update town.cases set investigation = $2 where id = $1`, caseID, inv.ID); err != nil {
		return err
	}
	out.Investigations = append(out.Investigations, inv)
	return nil
}

// approvalBody is what the overseer reads before approving: the load and the trial.
func approvalBody(s *watch.Spec, res ApplyOut, output string) string {
	return fmt.Sprintf("Runs every %s (%.0f runs an hour), timeout %s, output %s. Trial: %d findings.\n%s",
		s.Every, s.CallsPerHour(), s.Timeout, s.Output, res.Findings, runes.Cut(output, 2000, ""))
}

func nullJSON(b json.RawMessage) any {
	if len(b) == 0 {
		return nil
	}
	return string(b)
}

// Investigation is a responder investigation intake created.
type Investigation struct {
	ID   string `json:"id"`
	Case string `json:"case"`
}

func tail(stderr string) string {
	if stderr = strings.TrimSpace(stderr); stderr == "" {
		return ""
	}
	if len(stderr) > 500 {
		stderr = stderr[len(stderr)-500:]
	}
	return "; stderr: " + stderr
}

func nilIfEmpty(s string) any {
	if s == "" {
		return nil
	}
	return s
}
