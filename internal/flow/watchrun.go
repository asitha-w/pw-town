package flow

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/dbos-inc/dbos-transact-golang/dbos"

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

// WatchRunIn is the runner's script input. The body is not a secret; the run's token is never
// here: the runner claims it from the core (POST /v1/runs/<run>/claim).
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

// ApplyIn is a probe's run and its output, as the probe applies it.
type ApplyIn struct {
	Name    string      `json:"name"`
	Version int         `json:"version"`
	Kind    string      `json:"kind"`
	Run     string      `json:"run"`
	Body    string      `json:"body"`
	Out     WatchRunOut `json:"out"`
}

// outcome is a run's outcome label: waiting (on a connection: the script did not run), ok or failed.
func outcome(ok bool, waiting string) string {
	if waiting != "" {
		return "waiting"
	}
	return map[bool]string{true: "ok", false: "failed"}[ok]
}

// recordRun records a run (town.record, kind watch): its outcome, findings, error and output.
func recordRun(ctx context.Context, tx dbos.Tx, in ApplyIn, out ApplyOut) error {
	_, err := tx.Exec(ctx, `insert into town.record (kind, name, run, labels, measures, body)
		select $1, $2, $3, jsonb_build_object('run', $4::text, 'version', $5::int, 'outcome', $6::text),
			jsonb_build_object('findings', $7::int, 'opened', $8::int, 'resolved', $9::int, 'settled', $12::int),
			jsonb_strip_nulls(jsonb_build_object('error', nullif($10, ''), 'output', $11::text))
		where not exists (select 1 from town.record where kind = $1 and run = $3)`, RecordWatch, in.Name, in.Run, in.Kind, in.Version,
		outcome(out.OK, in.Out.Waiting), out.Findings, out.New, out.Resolved, out.Error, runes.Cut(in.Out.Output, 4000, "\n… (cut)"), out.Settled)
	return err
}

// ApplyOut is what applying a run changed.
type ApplyOut struct {
	OK        bool     `json:"ok"`
	Findings  int      `json:"findings"`
	Error     string   `json:"error,omitempty"`
	New       int      `json:"new"`       // Works it started
	Refreshed int      `json:"refreshed"` // Works it told the finding is still there
	Resolved  int      `json:"resolved"`  // Works it told the finding is gone
	Settled   int      `json:"settled"`   // findings printed again unchanged after an answer: no Work
	Works     []string `json:"works,omitempty"`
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
	id := fmt.Sprintf("watch-%s-%s.%s", in.Name, in.Kind, newID())
	_, err := dbos.RunWorkflow(c.F.Ctx, c.probe, in, dbos.WithWorkflowID(id), dbos.WithQueue(c.F.Queues[QueueCore]),
		dbos.WithWorkflowAttributes(attrs(WfProbe, "", map[string]any{"watch": in.Name, "run": in.Kind})))
	return id, err
}

// probe is one run of a watch that StartWatch started.
func (c *Core) probe(ctx dbos.Context, in WatchTickIn) (string, error) {
	return c.runWatch(&run{c: c, ctx: ctx, wf: WfProbe, watch: in.Name}, in)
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

// runWatch (the body of probe) loads the version to run, then, as the unit script, issues the
// run's id, enqueues the script workflow on the watches queue (one at a time per watch: partition =
// name; trials before ticks) and waits; then it applies the output. It returns the script's
// workflow id.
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
		if err := c.Pool.QueryRow(sctx, `select coalesce(min((live->>'approved_at')::timestamptz), now()) from town.defs
			where kind = 'watch' and name = $1`, in.Name).Scan(&d.Since); err != nil {
			return d, err
		}
		if in.Kind == "tick" { // in backoff, or the town is stopped (pw stop): this tick is skipped
			var waiting bool
			err := c.Pool.QueryRow(sctx, `select `+Stopped+` or coalesce((select (live->>'until')::timestamptz > now()
				from town.defs where kind = 'watch' and name = $1 and state = 'active'), false)`, in.Name).Scan(&waiting)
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
		rec.Labels["outcome"] = outcome(out.OK, out.Waiting)
		return err
	})
	if err != nil {
		return id, err
	}
	return id, c.apply(w, ApplyIn{Name: in.Name, Version: def.Version, Kind: in.Kind, Run: id, Body: def.Body, Out: out})
}

// script issues a run's id, enqueues its script workflow and waits for it. A run that did not
// finish (no runner took it, or it was cancelled) is cancelled, so it never runs later, and fails.
func (c *Core) script(ctx dbos.Context, in WatchTickIn, def watchDef) (string, WatchRunOut, error) {
	var out WatchRunOut
	pid, err := dbos.GetWorkflowID(ctx)
	if err != nil {
		return "", out, err
	}
	run := pid + ".script"
	short, err := dbos.RunAsStep(ctx, func(sctx context.Context) (string, error) {
		var short string
		err := c.Pool.QueryRow(sctx, `select coalesce(town.id_of('run', $1), town.issue('run', $1))`, run).Scan(&short)
		return short, err
	}, dbos.WithStepName("run"))
	if err != nil {
		return run, out, err
	}
	timeout := def.Spec.Timeout
	prio := 2
	if in.Kind == "trial" {
		prio = 1
	}
	rin := WatchRunIn{Name: in.Name, Version: def.Version, Kind: in.Kind, Body: def.Body, Lang: def.Spec.Lang,
		TimeoutS: int(timeout / time.Second), MaxOutput: def.Spec.MaxOutput, Connections: def.Spec.Connections,
		Since: def.Since.UTC().Format(time.RFC3339)}
	h, err := dbos.Enqueue[WatchRunOut](ctx, QueueWatches, WfScript, rin, dbos.WithEnqueueWorkflowID(run),
		dbos.WithEnqueueQueuePartitionKey(in.Name), dbos.WithEnqueuePriority(uint(prio)), dbos.WithEnqueueTimeout(timeout+10*time.Minute),
		dbos.WithEnqueueAttributes(attrs(WfScript, "", map[string]any{"watch": in.Name, "run": short, "uses": c.watchConnections(def.Spec)})))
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
	return run, out, nil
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

func tail(stderr string) string {
	if stderr = strings.TrimSpace(stderr); stderr == "" {
		return ""
	}
	if len(stderr) > 500 {
		stderr = stderr[len(stderr)-500:]
	}
	return "; stderr: " + stderr
}
