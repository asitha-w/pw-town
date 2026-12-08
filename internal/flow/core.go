package flow

import (
	"errors"

	"github.com/dbos-inc/dbos-transact-golang/dbos"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/asitha-w/pw-town/internal/town"
)

// ErrNoWorkflow is an id that was never started.
var ErrNoWorkflow = errors.New("no such workflow")

// Core holds what the core's workflows need. Its methods are the core's workflows.
type Core struct {
	F    *Flow
	Pool *pgxpool.Pool
	Town *town.Config
	// Hook, when set, is called at named points of a workflow: tests use it to stop the core there.
	Hook func(point string)

	starts slots // investigations in their start reads (startSlot)
}

// RegisterCore registers the core's workflows.
func (c *Core) RegisterCore(ctx dbos.Context) {
	dbos.RegisterWorkflow(ctx, c.schedule, dbos.WithWorkflowName(WfSchedule))
	dbos.RegisterWorkflow(ctx, c.probe, dbos.WithWorkflowName(WfProbe))
	dbos.RegisterWorkflow(ctx, c.intake, dbos.WithWorkflowName(WfIntake))
	dbos.RegisterWorkflow(ctx, c.investigation, dbos.WithWorkflowName(WfWork))
	dbos.RegisterWorkflow(ctx, c.upkeep, dbos.WithWorkflowName(WfUpkeep))
	dbos.RegisterWorkflow(ctx, c.theme, dbos.WithWorkflowName(WfTheme))
}
