package flow

import (
	"context"
	"time"

	"github.com/dbos-inc/dbos-transact-golang/dbos"
)

// upkeep is the daily prune and roll-up. DBOS keeps every finished workflow until it is deleted;
// a Work writes what people need into knowledge and town.record as it ends, so DBOS's record of it
// (its runs, waits and messages) is needed only while it runs, and for a while after to look back on.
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
			return r, tx.QueryRow(tctx, RollUpSQL, c.Town.Limits.RecordKeep(), wf).Scan(&r[0], &r[1], new(int64))
		}, dbos.WithStepName("rollup"))
		rec.Measures["records"], rec.Measures["days"] = float64(r[0]), float64(r[1])
		return err
	})
	if err != nil {
		return n, err
	}
	return n, err
}

// factsOf is each town.record of from as its day's totals keep it: its day (UTC), its
// name, the labels the Trends group by with its kind, and its measures with n = 1 and the counts a
// figure needs of a measure's value (retried: attempt > 1; late: late_ms over a minute; first_round:
// an answer at round 0 or 1). Records of kind day are already in this shape.
func factsOf(from string) string {
	return `select date_trunc('day', at, 'UTC') as day, name, jsonb_strip_nulls(jsonb_build_object('kind', kind, 'outcome', labels->'outcome',
	'profile', labels->'profile', 'model', labels->'model', 'watch', labels->'watch', 'by', labels->'by', 'playbook', labels->'playbook',
	'reason', labels->'reason', 'runner', labels->'runner', 'run', labels->'run', 'target', labels->'target',
	'connection', labels->'connection', 'tool', labels->'tool', 'refused', labels->'refused')) as labels,
	jsonb_strip_nulls((measures - 'steps_from' - 'steps_to') || jsonb_build_object('n', 1,
	'retried', case when (measures->>'attempt')::float8 > 1 then 1 end, 'late', case when (measures->>'late_ms')::float8 > 60000 then 1 end,
	'first_round', case when name = 'answer' and (measures->>'round')::float8 <= 1 then 1 end)) as measures from ` + from
}

// RecordFacts is the one path the Trends read town.record by: the day records, and every unit,
// control and call record since (an SQL expression) through factsOf. A figure summed over it is the
// same before and after upkeep rolls a day up.
func RecordFacts(since string) string {
	return `select at as day, name, labels, measures from town.record where kind = '` + RecordDay + `' and at >= ` + since + `
	union all ` + factsOf(`town.record where kind in ('unit', 'control', 'call') and at >= `+since)
}

// RollUpSQL clears the body of every record older than its kind's body_days (town.enums), deletes
// the records older than $1 days (from the start of that day, UTC) but those a level is counted from
// (Standing: Works, misses, pw again, calls that changed something) and leaves a day record per day,
// name and kept labels with the sums of factsOf's measures; run is $2. It returns the records
// deleted, the day records written and the bodies cleared.
var RollUpSQL = `with old as (select date_trunc('day', now() - make_interval(days => $1), 'UTC') as before),
cleared as (update town.record r set body = null from town.enums e, old where e.set = 'record' and e.value = r.kind and r.body is not null
	and (r.at >= old.before or ` + levelKept + `) and r.at < now() - make_interval(days => coalesce((e.doc->>'body_days')::int, 0)) returning 1),
gone as (delete from town.record using old where kind <> '` + RecordDay + `' and at < old.before and not ` + levelKept + ` returning town.record.*),
put as (insert into town.record (kind, at, name, run, labels, measures)
	select '` + RecordDay + `', day, name, $2, labels, jsonb_object_agg(k, v) from (select f.day, f.name, f.labels, m.key as k, sum(m.value::float8) as v
	from (` + factsOf("gone") + `) f, jsonb_each_text(f.measures) m group by 1, 2, 3, 4) t group by day, name, labels returning 1)
select (select count(*) from gone), (select count(*) from put), (select count(*) from cleared)`

// levelKept is a record upkeep keeps (its body still cleared): one Standing counts a level from.
const levelKept = `(kind in ('` + RecordWork + `', '` + RecordMiss + `') or kind = '` + RecordControl + `' and name = 'again'
	or kind = '` + RecordCall + `' and labels @> '{"change": "yes"}')`

// Prune deletes finished top-level workflows that completed before t, each with its children, and
// returns how many top-level workflows it deleted: a Work with its runs, waits and messages, a
// proposal, a watch's run. A workflow with a parent goes with its parent, and DBOS deletes a tree
// whatever state its members are in, so a tree with anything unfinished under it is left whole
// until a later run. The readable ids (work-, run-, item-) of what it deleted go with it.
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
			if err == nil {
				_, err = c.Pool.Exec(context.Background(), `delete from town.enums e where e.set = 'id' and e.value ~ '^(work|run|item)-'
					and not exists (select 1 from dbos.workflow_status w where w.workflow_uuid = e.ref)`)
			}
			if err == nil { // a settled hand-off: its outcome is in the call's record
				_, err = c.Pool.Exec(context.Background(), `delete from town.handoffs where state in ('done','lost') and at < $1`, before)
			}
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
