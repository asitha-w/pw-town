package flow

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/dbos-inc/dbos-transact-golang/dbos"
	"github.com/jackc/pgx/v5"

	"github.com/asitha-w/pw-town/internal/town"
	"github.com/asitha-w/pw-town/internal/watch"
)

// WatchSchedule is a watch's DBOS schedule; JobSchedule a job's.
func WatchSchedule(watchName string) string { return "watch:" + watchName }
func JobSchedule(job string) string         { return "job:" + job }

// schedCtx is a schedule's target: a watch (its probe), or a job (intake, with the job's goal).
type schedCtx struct {
	Name string `json:"name"`
	Kind string `json:"kind,omitempty"` // "" a watch, town.JobKind a job
}

// Cron is the wall-clock schedule for a watch's every:, and the period it really keeps. Every process
// of the town runs DBOS's scheduler and DBOS names a tick by its scheduled time, so the processes
// agree on one tick only on a grid that does not depend on when each started: a divisor of an
// hour in minutes, or of a day in hours, in UTC. Another every: takes the nearest of those
// (a tie takes the shorter).
func Cron(every time.Duration) (string, time.Duration) {
	type slot struct {
		d    time.Duration
		spec string
	}
	var slots []slot
	for _, m := range []int{1, 2, 3, 4, 5, 6, 10, 12, 15, 20, 30} {
		slots = append(slots, slot{time.Duration(m) * time.Minute, fmt.Sprintf("0 */%d * * * *", m)})
	}
	for _, h := range []int{1, 2, 3, 4, 6, 8, 12} {
		slots = append(slots, slot{time.Duration(h) * time.Hour, fmt.Sprintf("0 0 */%d * * *", h)})
	}
	slots = append(slots, slot{24 * time.Hour, "0 0 0 * * *"})
	best := slots[0]
	for _, x := range slots[1:] {
		if (x.d - every).Abs() < (best.d - every).Abs() {
			best = x
		}
	}
	return "CRON_TZ=UTC " + best.spec, best.d
}

// NextTick is the first tick of a watch's grid after t.
func NextTick(every time.Duration, t time.Time) time.Time {
	_, d := Cron(every)
	return t.UTC().Truncate(d).Add(d)
}

// SyncSchedules makes the DBOS schedules match the watches and jobs: one per active or paused
// one, at its version's every:, paused when it is, and the daily upkeep; any other watch, job or
// town schedule is deleted. Called by the
// API after a watch changes state and at start (ApplySchedules is refused inside a workflow).
// Missed ticks are not replayed.
func (c *Core) SyncSchedules(ctx context.Context) error {
	rows, err := c.Pool.Query(ctx, `select kind, name, body, state from town.defs where kind in ('watch','job') and state in ('active','paused')`)
	if err != nil {
		return err
	}
	type live struct {
		kind, name, state, sched string
		every                    time.Duration
	}
	var ws []live
	var l live
	var body string
	if _, err := pgx.ForEachRow(rows, []any{&l.kind, &l.name, &body, &l.state}, func() error {
		if l.kind == town.JobKind {
			if j, err := town.ParseJob(body, nil); err == nil {
				l.every, l.sched = j.Every, JobSchedule(l.name)
				ws = append(ws, l)
			}
		} else if s, err := watch.Parse(body); err == nil {
			l.every, l.sched, l.kind = s.Every, WatchSchedule(l.name), ""
			ws = append(ws, l)
		}
		return nil
	}); err != nil {
		return err
	}
	want := map[string]bool{}
	var specs []dbos.ScheduleSpec
	for _, w := range ws {
		want[w.sched] = true
		spec, _ := Cron(w.every)
		specs = append(specs, dbos.ScheduleSpec{ScheduleName: w.sched, Schedule: spec,
			Workflow: c.schedule, Context: schedCtx{Name: w.name, Kind: w.kind}, QueueName: QueueCore})
	}
	want[ScheduleUpkeep] = true
	specs = append(specs, dbos.ScheduleSpec{ScheduleName: ScheduleUpkeep, Schedule: "CRON_TZ=UTC 0 30 3 * * *",
		Workflow: c.upkeep, QueueName: QueueCore})
	if len(specs) > 0 {
		if err := dbos.ApplySchedules(c.F.Ctx, specs); err != nil {
			return fmt.Errorf("apply schedules: %w", err)
		}
	}
	for _, w := range ws {
		set := dbos.ResumeSchedule
		if w.state == "paused" {
			set = dbos.PauseSchedule
		}
		if err := set(c.F.Ctx, w.sched); err != nil {
			return err
		}
	}
	all, err := dbos.ListSchedules(c.F.Ctx)
	if err != nil {
		return err
	}
	for _, s := range all {
		// the town's own schedules too: one under a name the town no longer uses would start a
		// workflow nothing answers to
		if (strings.HasPrefix(s.ScheduleName, "watch:") || strings.HasPrefix(s.ScheduleName, "job:") ||
			strings.HasPrefix(s.ScheduleName, "town:")) && !want[s.ScheduleName] {
			if err := dbos.DeleteSchedule(c.F.Ctx, s.ScheduleName); err != nil {
				return err
			}
		}
	}
	return nil
}

// schedule is what a watch's or a job's schedule starts (its id is set by DBOS): as the unit fire,
// it starts its target as a child, a watch's probe or, for a job, intake with the job's goal, and
// records how late the fire was. A schedule starts it with no attributes, so it sets its own. Each
// process of the town fires the same tick; DBOS starts one workflow per tick (its id is the
// schedule and the scheduled time), so the others end before they get here.
func (c *Core) schedule(ctx dbos.Context, in dbos.ScheduledWorkflowInput) (any, error) {
	sc, err := dbos.DecodeScheduleContext[schedCtx](in)
	if err != nil || sc.Name == "" {
		return nil, err
	}
	id, err := dbos.GetWorkflowID(ctx)
	if err != nil {
		return nil, err
	}
	w := &run{c: c, ctx: ctx, wf: WfSchedule, threadID: WatchThread(sc.Name), watch: sc.Name}
	more := map[string]any{"watch": sc.Name, "run": "tick"}
	if sc.Kind == town.JobKind {
		w.threadID, w.watch, more = JobThread(sc.Name), "", map[string]any{"job": sc.Name, "signal": SigJob}
	}
	if err := w.tag(more); err != nil {
		return nil, err
	}
	var out any
	err = w.unit(Unit{Name: UnitFire}, func(rec *Rec) error {
		late, err := dbos.RunAsStep(ctx, func(context.Context) (time.Duration, error) {
			return time.Since(in.ScheduledTime), nil
		}, dbos.WithStepName("late"))
		rec.Measures["late_ms"] = float64(max(late, 0).Milliseconds())
		rec.Labels["target"], rec.Labels["outcome"] = WfProbe, "started"
		if err != nil {
			return err
		}
		if sc.Kind == town.JobKind {
			rec.Labels["target"], rec.Labels["job"] = SigJob, sc.Name
			out, err = c.fireJob(ctx, w, id, sc.Name, more)
			if out == nil && err == nil {
				rec.Labels["outcome"] = "skipped"
			}
			return err
		}
		h, err := dbos.RunWorkflow(ctx, c.probe, WatchTickIn{Name: sc.Name, Kind: "tick"}, dbos.WithWorkflowID(id+".probe"),
			dbos.WithQueue(c.F.Queues[QueueCore]), dbos.WithWorkflowAttributes(attrs(WfProbe, w.threadID, more)))
		if err == nil {
			out, err = h.GetResult()
		}
		return err
	})
	return out, err
}

// fireJob starts a job's intake with its goal and waits for it; nil when the job is retired or
// paused since the tick was scheduled, or the town is stopped (pw stop).
func (c *Core) fireJob(ctx dbos.Context, w *run, id, name string, more map[string]any) (any, error) {
	goal, err := dbos.RunAsStep(ctx, func(sctx context.Context) (string, error) {
		var body string
		var stopped bool
		err := c.Pool.QueryRow(sctx, `select body, exists (select 1 from town.settings where key = 'stopped') from town.defs
			where kind = 'job' and name = $1 and state = 'active'`, name).Scan(&body, &stopped)
		if err != nil || stopped {
			return "", nil
		}
		j, err := town.ParseJob(body, nil)
		return j.Goal, err
	}, dbos.WithStepName("load"))
	if err != nil || goal == "" {
		return nil, err
	}
	h, err := dbos.RunWorkflow(ctx, c.intake, Signal{Kind: SigJob, Thread: w.threadID, Job: name, By: "job:" + name, Goal: goal},
		dbos.WithWorkflowID(id+".intake"), dbos.WithQueue(c.F.Queues[QueueCore]), dbos.WithWorkflowAttributes(attrs(WfIntake, w.threadID, more)))
	if err != nil {
		return nil, err
	}
	return h.GetResult()
}

// Backoff is the delay before the next tick after failures in a row: none under 3, then twice
// every:, doubling, at most an hour.
func Backoff(every time.Duration, failures int) time.Duration {
	if failures < 3 {
		return 0
	}
	d := every
	for i := 2; i < failures && d < time.Hour; i++ {
		d *= 2
	}
	return min(d, time.Hour)
}
