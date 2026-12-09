package api

import (
	"context"
	"strings"
	"time"

	"github.com/dbos-inc/dbos-transact-golang/dbos"
	"github.com/jackc/pgx/v5"
	"github.com/robfig/cron/v3"

	"github.com/asitha-w/pw-town/internal/api/client"
	"github.com/asitha-w/pw-town/internal/flow"
	"github.com/asitha-w/pw-town/internal/runes"
	"github.com/asitha-w/pw-town/internal/town"
)

// Workflows is the Health tab's Workflows and queues section and Last failures, from DBOS's aggregates, queues and
// failed workflows (its client), town.yaml's runners and the inbox rows a workflow waits on a person
// for. DBOS's aggregates scan its workflow history: the page reads them only when Health is shown.
func (s *Server) Workflows(ctx context.Context) (client.Workflows, error) {
	e := client.Workflows{Workflows: []client.WorkflowRow{}, Failures: []client.FailureRow{}}
	if s.Core == nil || s.Core.F == nil {
		return e, nil
	}
	d := s.Core.F.Ctx
	rows := map[string]*client.WorkflowRow{}
	for _, n := range []string{flow.WfSchedule, flow.WfProbe, flow.WfScript, flow.WfIntake, flow.WfWork, flow.WfAgent, flow.WfUpkeep, flow.WfTheme} {
		e.Workflows = append(e.Workflows, client.WorkflowRow{Name: n})
	}
	for i := range e.Workflows {
		rows[e.Workflows[i].Name] = &e.Workflows[i]
	}
	live, err := dbos.GetWorkflowAggregates(d, dbos.GetWorkflowAggregatesInput{GroupByName: true, GroupByStatus: true, SelectCount: true,
		Status: []dbos.WorkflowStatusType{dbos.WorkflowStatusEnqueued, dbos.WorkflowStatusDelayed, dbos.WorkflowStatusPending}})
	if err != nil {
		return e, err
	}
	ended, err := dbos.GetWorkflowAggregates(d, dbos.GetWorkflowAggregatesInput{GroupByName: true, GroupByStatus: true, SelectCount: true,
		CompletedAfter: time.Now().Add(-24 * time.Hour), Status: []dbos.WorkflowStatusType{dbos.WorkflowStatusSuccess,
			dbos.WorkflowStatusCancelled, dbos.WorkflowStatusError, dbos.WorkflowStatusMaxRecoveryAttemptsExceeded}})
	if err != nil {
		return e, err
	}
	for _, a := range append(live, ended...) {
		n, st := a.Group["name"], a.Group["status"]
		if n == nil || st == nil || a.Count == nil || rows[*n] == nil {
			continue
		}
		r := rows[*n]
		switch dbos.WorkflowStatusType(*st) {
		case dbos.WorkflowStatusPending:
			r.Running += int(*a.Count)
		case dbos.WorkflowStatusEnqueued, dbos.WorkflowStatusDelayed:
			r.Queued += int(*a.Count)
		case dbos.WorkflowStatusSuccess:
			r.Done += int(*a.Count)
		case dbos.WorkflowStatusCancelled:
			r.Cancelled += int(*a.Count)
		default:
			r.Failed += int(*a.Count)
		}
	}
	// only work waits on a person: its open question and plan rows, keyed by its id
	if err := s.Pool.QueryRow(ctx, `select count(distinct split_part(wait_key, ':', 1)) from town.inbox where state = 'open'
		and kind = 'direction' and (message = 'plan' or message like 'reply:%')`).Scan(&rows[flow.WfWork].Person); err != nil {
		return e, err
	}
	if e.Queues, err = queueLoads(d, flow.QueuesOf(s.Town)...); err != nil {
		return e, err
	}
	if s.Town != nil {
		for _, r := range s.Town.Runners {
			e.Runners = append(e.Runners, client.RunnerRow{Name: r.Name, Where: r.Where, Serves: r.Serves})
		}
	}
	ws, err := dbos.ListWorkflows(d, dbos.WithFilterStatus(dbos.WorkflowStatusError, dbos.WorkflowStatusMaxRecoveryAttemptsExceeded),
		dbos.WithFilterSortDesc(), dbos.WithFilterLimit(10), dbos.WithFilterLoadInput(false), dbos.WithFilterLoadOutput(false))
	for _, w := range ws {
		f := client.FailureRow{ID: w.ID, Name: w.Name, At: w.UpdatedAt}
		f.Thread, _ = w.Attributes["thread"].(string)
		if w.Error != nil {
			f.Error = runes.Cut(w.Error.Error(), 200, "…")
		}
		e.Failures = append(e.Failures, f)
	}
	return e, err
}

// schedules are DBOS's schedules (watches, jobs and upkeep) with the next point of their cron, and
// their last fire and its late_ms from their newest fire record of the last two days, longer than
// any schedule's interval (DBOS's last fire resets when the core re-applies the schedules at start,
// and stands in when there is no record; upkeep has none). DBOS's schedules are one row each and the
// fire records are read through telemetry_by: cheap enough for the Activity tab's every tick.
func (s *Server) schedules(ctx context.Context) ([]client.NextRun, error) {
	all, err := dbos.ListSchedules(s.Core.F.Ctx)
	if err != nil {
		return nil, err
	}
	type fire struct {
		at time.Time
		ms int64
	}
	last := map[string]*fire{}
	rows, err := s.Pool.Query(ctx, `select distinct on (labels->>'job', labels->>'watch') coalesce(labels->>'job', ''), coalesce(labels->>'watch', ''),
		at, (measures->>'late_ms')::bigint from town.telemetry where kind = $1 and name = $2 and at > now() - interval '2 days'
		order by labels->>'job', labels->>'watch', id desc`, flow.TelemetryUnit, flow.UnitFire)
	if err != nil {
		return nil, err
	}
	var job, w string
	var f fire
	if _, err := pgx.ForEachRow(rows, []any{&job, &w, &f.at, &f.ms}, func() error {
		x := f
		if job != "" {
			last[flow.JobSchedule(job)] = &x
		} else {
			last[flow.WatchSchedule(w)] = &x
		}
		return nil
	}); err != nil {
		return nil, err
	}
	defs := map[string]string{}
	q, err := s.Pool.Query(ctx, `select kind || ':' || name, state from town.defs where kind in ('watch','job') and state in ('active','paused')`)
	if err != nil {
		return nil, err
	}
	var sched, state string
	if _, err := pgx.ForEachRow(q, []any{&sched, &state}, func() error {
		defs[sched] = state
		return nil
	}); err != nil {
		return nil, err
	}
	stopped, _ := s.stopFlag(ctx)
	parse := cron.NewParser(cron.Second | cron.Minute | cron.Hour | cron.Dom | cron.Month | cron.Dow | cron.Descriptor)
	out := []client.NextRun{}
	for _, sc := range all {
		r := client.NextRun{Name: sc.ScheduleName, Kind: "upkeep", State: strings.ToLower(string(sc.Status)), Last: sc.LastFiredAt, Cron: sc.Schedule}
		if k, n, ok := cutSched(sc.ScheduleName); ok {
			r.Kind, r.Name = k, n
		}
		spec := sc.Schedule
		if sc.CronTimezone != "" {
			spec = "CRON_TZ=" + sc.CronTimezone + " " + spec
		}
		if p, err := parse.Parse(spec); err == nil && sc.Status == dbos.ScheduleStatusActive {
			r.At = p.Next(time.Now())
		}
		r.Controls = scheduleControls(sc.ScheduleName, defs, stopped)
		if r.Kind == town.JobKind && r.State == "paused" {
			r.Paused = s.paused(ctx, r.Kind, r.Name)
		}
		if f := last[sc.ScheduleName]; f != nil {
			r.Last, r.LateMs = &f.at, &f.ms
		}
		out = append(out, r)
	}
	return out, nil
}
