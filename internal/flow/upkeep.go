package flow

import (
	"context"
	"fmt"
	"time"

	"github.com/dbos-inc/dbos-transact-golang/dbos"
	"github.com/jackc/pgx/v5"

	"github.com/asitha-w/pw-town/internal/api/client"
	"github.com/asitha-w/pw-town/internal/know"
	"github.com/asitha-w/pw-town/internal/runes"
)

// upkeep is the daily prune, roll-up and letting go of finished Threads. DBOS keeps every finished workflow until it is deleted; the town
// writes what people need into its own tables as work ends (Threads, investigations, plans, tasks,
// watch runs, records), so DBOS's record is needed only while work runs, and for a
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
			return r, tx.QueryRow(tctx, RollUpSQL, c.Town.Limits.RecordKeep(), wf).Scan(&r[0], &r[1], new(int64))
		}, dbos.WithStepName("rollup"))
		rec.Measures["records"], rec.Measures["days"] = float64(r[0]), float64(r[1])
		return err
	})
	if err != nil {
		return n, err
	}
	err = w.unit(Unit{Name: UnitSettle}, func(rec *Rec) error {
		done, err := dbos.RunAsStep(ctx, func(sctx context.Context) (int, error) { return c.SettleThreads(sctx, ThreadGrace) }, dbos.WithStepName("settle"))
		rec.Measures["threads"] = float64(done)
		return err
	})
	return n, err
}

// ThreadGrace is how long a finished Thread stays before upkeep lets go of it, so a finding that
// comes back within the day is the same Thread.
const ThreadGrace = 24 * time.Hour

// SettleThreads lets go of the Threads that are no longer work. A Thread is work while its finding is
// live, an investigation runs or waits, a later look is due, an inbox item is open under it, or
// you have not seen it. One that is none of these for grace (a watch's or an alert's: gone; one
// you or the Mayor opened: seen) is deleted with its investigations, plans, tasks, their ids and
// its inbox items. What it found stays in Town knowledge: an answer was written to the node
// work/<thread> when its investigation ended, and a Thread that had an investigation gets a closing
// line there (its key, which is the address of the issue, pull request or alert, when it was
// seen and gone, and what it cost). town.record keeps what happened under it. A key that
// comes back later opens a new Thread. Standing Threads stay. Returns how many it let go.
func (c *Core) SettleThreads(ctx context.Context, grace time.Duration) (int, error) {
	n := 0
	err := pgx.BeginFunc(ctx, c.Pool, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `select t.id, t.key, t.title, t.source, coalesce(t.watch, ''), t.findings, t.first_seen_at, coalesce(t.gone_at, t.seen_at),
			(select count(*) from town.investigations i where i.thread_id = t.id),
			`+Spent(`work = t.id`)+`
			from town.threads t where not t.standing and t.work = 'idle' and t.seen_at is not null
			and (t.gone_at < now() - $1::interval or (t.source in ('overseer', 'mayor') and t.seen_at < now() - $1::interval))
			and not exists (select 1 from town.investigations i where i.thread_id = t.id and i.outcome is null)
			and coalesce((select i.stop_reason from town.investigations i where i.thread_id = t.id order by i.created_at desc limit 1), '') <> 'later'
			and not exists (select 1 from town.inbox b where b.thread_id = t.id and b.state = 'open')
			order by t.id limit 500 for update of t skip locked`, fmt.Sprintf("%d seconds", int(grace.Seconds())))
		if err != nil {
			return err
		}
		var ids []string
		var lines []client.KnowLine
		for rows.Next() {
			var id, key, title, source, watch string
			var findings, invs int
			var first, end time.Time
			var cost float64
			if err := rows.Scan(&id, &key, &title, &source, &watch, &findings, &first, &end, &invs, &cost); err != nil {
				return err
			}
			ids = append(ids, id)
			if invs == 0 { // a finding that came and went with no work: the watch's runs hold it
				continue
			}
			from := source
			if watch != "" {
				from = "watch " + watch
			}
			lines = append(lines, client.KnowLine{Node: "work/" + id, Type: "work", Title: title, Key: "thread:" + id + ":closed",
				Log: runes.Cut(fmt.Sprintf("thread closed: %s (from %s); first seen %s, done %s; %d finding(s), %d investigation(s), $%.2f",
					key, from, first.UTC().Format(time.DateOnly), end.UTC().Format(time.DateOnly), findings, invs, cost), 2000, "")})
		}
		if err := rows.Err(); err != nil || len(ids) == 0 {
			return err
		}
		if len(lines) > 0 {
			if err := know.Apply(ctx, tx, Producer, "upkeep", lines); err != nil {
				return err
			}
		}
		const invs = `(select id from town.investigations where thread_id = any($1))`
		const tasks = `(select id from town.tasks where investigation in ` + invs + `)`
		for _, q := range []string{
			`delete from town.inbox where thread_id = any($1)`,
			`delete from town.enums where set = 'id' and (value like 'investigation-%' and ref in ` + invs + ` or value like 'run-%' and ref in ` + tasks + `)`,
			`delete from town.tasks where investigation in ` + invs,
			`delete from town.plans where investigation in ` + invs,
			`delete from town.investigations where thread_id = any($1)`,
			`delete from town.threads where id = any($1)`,
		} {
			if _, err := tx.Exec(ctx, q, ids); err != nil {
				return err
			}
		}
		n = len(ids)
		return nil
	})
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
// the records older than $1 days (from the start of that day, UTC) and leaves a day record per day,
// name and kept labels with the sums of factsOf's measures; run is $2. It returns the records
// deleted, the day records written and the bodies cleared.
var RollUpSQL = `with old as (select date_trunc('day', now() - make_interval(days => $1), 'UTC') as before),
cleared as (update town.record r set body = null from town.enums e, old where e.set = 'record' and e.value = r.kind and r.body is not null
	and r.at >= old.before and r.at < now() - make_interval(days => coalesce((e.doc->>'body_days')::int, 0)) returning 1),
gone as (delete from town.record using old where kind <> '` + RecordDay + `' and at < old.before returning town.record.*),
put as (insert into town.record (kind, at, name, run, labels, measures)
	select '` + RecordDay + `', day, name, $2, labels, jsonb_object_agg(k, v) from (select f.day, f.name, f.labels, m.key as k, sum(m.value::float8) as v
	from (` + factsOf("gone") + `) f, jsonb_each_text(f.measures) m group by 1, 2, 3, 4) t group by day, name, labels returning 1)
select (select count(*) from gone), (select count(*) from put), (select count(*) from cleared)`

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
