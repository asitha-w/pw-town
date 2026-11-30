package flow

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/dbos-inc/dbos-transact-golang/dbos"
	"github.com/jackc/pgx/v5"

	"github.com/asitha-w/pw-town/internal/watch"
)

// ScheduleName is a watch's DBOS schedule.
func ScheduleName(watchName string) string { return "watch:" + watchName }

type schedCtx struct {
	Name string `json:"name"`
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

// SyncSchedules makes the DBOS schedules match the watches: one per active or paused watch, at its
// version's every:, paused when the watch is; any other watch schedule is deleted. Called by the
// API after a watch changes state and at start (ApplySchedules is refused inside a workflow).
// Missed ticks are not replayed.
func (c *Core) SyncSchedules(ctx context.Context) error {
	rows, err := c.Pool.Query(ctx, `select name, body, state from town.defs where kind = 'watch' and state in ('active','paused')`)
	if err != nil {
		return err
	}
	type live struct {
		name, state string
		every       time.Duration
	}
	var ws []live
	var l live
	var body string
	if _, err := pgx.ForEachRow(rows, []any{&l.name, &body, &l.state}, func() error {
		if s, err := watch.Parse(body); err == nil {
			l.every = s.Every
			ws = append(ws, l)
		}
		return nil
	}); err != nil {
		return err
	}
	want := map[string]bool{}
	var specs []dbos.ScheduleSpec
	for _, w := range ws {
		want[ScheduleName(w.name)] = true
		spec, _ := Cron(w.every)
		specs = append(specs, dbos.ScheduleSpec{ScheduleName: ScheduleName(w.name), Schedule: spec,
			Workflow: c.watchTick, Context: schedCtx{Name: w.name}, QueueName: QueueCore})
	}
	specs = append(specs, dbos.ScheduleSpec{ScheduleName: ScheduleRetention, Schedule: "CRON_TZ=UTC 0 30 3 * * *",
		Workflow: c.retention, QueueName: QueueCore})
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
		if err := set(c.F.Ctx, ScheduleName(w.name)); err != nil {
			return err
		}
	}
	all, err := dbos.ListSchedules(c.F.Ctx)
	if err != nil {
		return err
	}
	for _, s := range all {
		if strings.HasPrefix(s.ScheduleName, "watch:") && !want[s.ScheduleName] {
			if err := dbos.DeleteSchedule(c.F.Ctx, s.ScheduleName); err != nil {
				return err
			}
		}
	}
	return nil
}

// watchTick is what a watch's schedule starts (its id is set by DBOS): one tick of the active version.
func (c *Core) watchTick(ctx dbos.Context, in dbos.ScheduledWorkflowInput) (any, error) {
	sc, err := dbos.DecodeScheduleContext[schedCtx](in)
	if err != nil || sc.Name == "" {
		return nil, err
	}
	// Each process of the town fires the same tick; DBOS starts one workflow per tick (its id is the
	// schedule and the scheduled time), so the others end before they get here.
	return c.runWatch(ctx, WatchTickIn{Name: sc.Name, Kind: "tick"})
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
