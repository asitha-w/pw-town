package flow

import (
	"context"
	"time"

	"github.com/dbos-inc/dbos-transact-golang/dbos"
)

// upkeep is the daily prune. DBOS keeps every finished workflow until it is deleted; the town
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
	return n, err
}

// Prune deletes finished top-level workflows that completed before t, each with its children, and
// returns how many top-level workflows it deleted. A workflow with a parent goes with its parent,
// so a running investigation keeps the record of its steps.
func (c *Core) Prune(before time.Time) (int, error) {
	n := 0
	for range 100 { // at most 50 000 a run; the next day takes the rest
		ws, err := dbos.ListWorkflows(c.F.Ctx, dbos.WithFilterStatus(dbos.WorkflowStatusSuccess, dbos.WorkflowStatusError,
			dbos.WorkflowStatusCancelled, dbos.WorkflowStatusMaxRecoveryAttemptsExceeded), dbos.WithFilterCompletedBefore(before),
			dbos.WithFilterHasParent(false), dbos.WithFilterLimit(500), dbos.WithFilterLoadInput(false), dbos.WithFilterLoadOutput(false))
		if err != nil || len(ws) == 0 {
			return n, err
		}
		ids := make([]string, len(ws))
		for i, w := range ws {
			ids[i] = w.ID
		}
		if err := dbos.DeleteWorkflows(c.F.Ctx, ids, dbos.WithDeleteChildren()); err != nil {
			return n, err
		}
		n += len(ids)
	}
	return n, nil
}
