package flow

import (
	"context"
	"time"

	"github.com/dbos-inc/dbos-transact-golang/dbos"
)

// upkeep is the daily prune and roll-up. DBOS keeps every finished workflow until it is deleted; the town
// writes what people need into its own tables as work ends (Cases, investigations, plans, tasks,
// watch runs, tool calls, usage), so DBOS's record is needed only while work runs, and for a
// while after to look back on.
func (c *Core) upkeep(ctx dbos.Context, _ dbos.ScheduledWorkflowInput) (int, error) {
	w := &run{c: c, ctx: ctx, wf: WfUpkeep}
	if err := w.tag(nil); err != nil {
		return 0, err
	}
	var n int
	err := w.unit(Unit{Name: UnitPrune}, func(rec *Rec) error {
		var err error
		n, err = dbos.RunAsStep(ctx, func(context.Context) (int, error) {
			return c.Prune(time.Now().Add(-c.Town.Limits.History()))
		}, dbos.WithStepName("prune"))
		rec.Measures["deleted"] = float64(n)
		return err
	})
	if err != nil {
		return n, err
	}
	err = w.unit(Unit{Name: UnitRollUp}, func(rec *Rec) error {
		wf, err := dbos.GetWorkflowID(ctx)
		if err != nil {
			return err
		}
		r, err := dbos.RunAsTransaction(ctx, c.F.DS, func(tctx context.Context, tx dbos.Tx) ([2]int64, error) {
			var r [2]int64
			return r, tx.QueryRow(tctx, RollUpSQL, c.Town.Limits.TelemetryKeep(), wf).Scan(&r[0], &r[1])
		}, dbos.WithStepName("rollup"))
		rec.Measures["records"], rec.Measures["days"] = float64(r[0]), float64(r[1])
		return err
	})
	return n, err
}

// factsOf is each town.telemetry record of from as its day's totals keep it: its day (UTC), its
// name, the labels the Trends group by with its kind, and its measures with n = 1 and the counts a
// figure needs of a measure's value (retried: attempt > 1; late: late_ms over a minute; first_round:
// an answer at round 0 or 1). Records of kind day are already in this shape.
func factsOf(from string) string {
	return `select date_trunc('day', at, 'UTC') as day, name, jsonb_strip_nulls(jsonb_build_object('kind', kind, 'outcome', labels->'outcome',
	'profile', labels->'profile', 'model', labels->'model', 'watch', labels->'watch', 'by', labels->'by', 'playbook', labels->'playbook',
	'reason', labels->'reason', 'runner', labels->'runner', 'run', labels->'run', 'target', labels->'target')) as labels,
	jsonb_strip_nulls((measures - 'steps_from' - 'steps_to') || jsonb_build_object('n', 1,
	'retried', case when (measures->>'attempt')::float8 > 1 then 1 end, 'late', case when (measures->>'late_ms')::float8 > 60000 then 1 end,
	'first_round', case when name = 'answer' and (measures->>'round')::float8 <= 1 then 1 end)) as measures from ` + from
}

// TelemetryFacts is the one path the Trends read town.telemetry by: the day records, and every
// other record since (an SQL expression) through factsOf. A figure summed over it is the same
// before and after upkeep rolls a day up.
func TelemetryFacts(since string) string {
	return `select at as day, name, labels, measures from town.telemetry where kind = '` + TelemetryDay + `' and at >= ` + since + `
	union all ` + factsOf(`town.telemetry where kind in ('unit', 'control') and at >= `+since)
}

// RollUpSQL deletes the records older than $1 days (from the start of that day, UTC) and leaves a
// day record per day, name and kept labels with the sums of factsOf's measures; run is $2. It
// returns the records deleted and the day records written.
var RollUpSQL = `with gone as (delete from town.telemetry where kind in ('unit', 'control')
	and at < date_trunc('day', now() - make_interval(days => $1), 'UTC') returning *),
put as (insert into town.telemetry (kind, at, name, run, labels, measures)
	select '` + TelemetryDay + `', day, name, $2, labels, jsonb_object_agg(k, v) from (select f.day, f.name, f.labels, m.key as k, sum(m.value::float8) as v
	from (` + factsOf("gone") + `) f, jsonb_each_text(f.measures) m group by 1, 2, 3, 4) t group by day, name, labels returning 1)
select (select count(*) from gone), (select count(*) from put)`

// Prune deletes finished top-level workflows that completed before t, each with its children, and
// returns how many top-level workflows it deleted. A workflow with a parent goes with its parent,
// and DBOS deletes a tree whatever state its members are in; work is a child of a short-lived
// intake and a later look a delayed child of an ended work, so a tree with anything unfinished
// under it is left whole until a later run.
func (c *Core) Prune(before time.Time) (int, error) {
	n, kept := 0, 0
	for range 100 { // at most 50 000 a run; the next day takes the rest
		live, err := c.liveRoots()
		if err != nil {
			return n, err
		}
		// oldest first: what this pass keeps stays ahead of what it has not seen
		ws, err := dbos.ListWorkflows(c.F.Ctx, dbos.WithFilterStatus(dbos.WorkflowStatusSuccess, dbos.WorkflowStatusError,
			dbos.WorkflowStatusCancelled, dbos.WorkflowStatusMaxRecoveryAttemptsExceeded), dbos.WithFilterCompletedBefore(before),
			dbos.WithFilterHasParent(false), dbos.WithFilterLimit(500), dbos.WithFilterOffset(kept), dbos.WithFilterLoadInput(false),
			dbos.WithFilterLoadOutput(false))
		if err != nil || len(ws) == 0 {
			return n, err
		}
		var ids []string
		for _, w := range ws {
			if live[w.ID] {
				kept++
			} else {
				ids = append(ids, w.ID)
			}
		}
		if len(ids) > 0 {
			if err := dbos.DeleteWorkflows(c.F.Ctx, ids, dbos.WithDeleteChildren()); err != nil {
				return n, err
			}
		}
		n += len(ids)
	}
	return n, nil
}

// liveRoots is the top-level workflow of every workflow that is not finished (pending, queued or
// delayed), found by walking parents up.
func (c *Core) liveRoots() (map[string]bool, error) {
	ws, err := dbos.ListWorkflows(c.F.Ctx, dbos.WithFilterStatus(dbos.WorkflowStatusPending, dbos.WorkflowStatusEnqueued,
		dbos.WorkflowStatusDelayed), dbos.WithFilterLoadInput(false), dbos.WithFilterLoadOutput(false))
	roots, seen := map[string]bool{}, map[string]bool{}
	for len(ws) > 0 && err == nil {
		var up []string
		for _, w := range ws {
			if w.ParentWorkflowID == "" {
				roots[w.ID] = true
			} else if !seen[w.ParentWorkflowID] {
				seen[w.ParentWorkflowID] = true
				up = append(up, w.ParentWorkflowID)
			}
		}
		ws = nil
		if len(up) > 0 {
			ws, err = dbos.ListWorkflows(c.F.Ctx, dbos.WithFilterWorkflowIDs(up...), dbos.WithFilterLoadInput(false), dbos.WithFilterLoadOutput(false))
		}
	}
	return roots, err
}
