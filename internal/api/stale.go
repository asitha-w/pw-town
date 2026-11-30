package api

import (
	"context"

	"github.com/dbos-inc/dbos-transact-golang/dbos"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/asitha-w/pw-town/internal/flow"
)

// sweepStale ends the unfinished work of any application version other than this one. DBOS
// recovers and dequeues only workflows of the version it runs, and a town has one core, so such a
// workflow would wait for good and its investigation would hold its Case. Its investigations end
// as stopped (stale-version), their tasks fail and their inbox rows are withdrawn; then each of
// those workflows is cancelled with its children. It returns how many workflows it cancelled.
func sweepStale(ctx context.Context, pool *pgxpool.Pool, d dbos.Context) (int, error) {
	ws, err := dbos.ListWorkflows(d, dbos.WithFilterStatus(dbos.WorkflowStatusPending, dbos.WorkflowStatusEnqueued,
		dbos.WorkflowStatusDelayed), dbos.WithFilterLoadInput(false), dbos.WithFilterLoadOutput(false))
	if err != nil {
		return 0, err
	}
	var stale, invs []string
	for _, w := range ws {
		if w.ApplicationVersion == "" || w.ApplicationVersion == flow.VersionTown {
			continue
		}
		stale = append(stale, w.ID)
		if w.Name == flow.WfInvestigation {
			invs = append(invs, w.ID)
		}
	}
	if len(stale) == 0 {
		return 0, nil
	}
	tx, err := pool.Begin(ctx)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback(ctx)
	for _, inv := range invs {
		if _, err := endWork(ctx, tx, inv, "stale-version"); err != nil {
			return 0, err
		}
		if _, err := tx.Exec(ctx, `update town.investigations set outcome = 'stopped', stop_reason = 'stale-version', closed_at = now()
			where id = $1 and outcome is null`, inv); err != nil {
			return 0, err
		}
	}
	if err := tx.Commit(ctx); err != nil {
		return 0, err
	}
	return len(stale), dbos.CancelWorkflows(d, stale, dbos.WithCancelChildren())
}
