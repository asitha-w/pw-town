package flow

import (
	"context"
	"errors"
	"sync"

	"github.com/dbos-inc/dbos-transact-golang/dbos"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/asitha-w/pw-town/internal/know"
	"github.com/asitha-w/pw-town/internal/town"
)

// ErrNoWorkflow is an id that was never started.
var ErrNoWorkflow = errors.New("no such workflow")

// Core holds what the core's workflows need. Its methods are the core's workflows.
type Core struct {
	F    *Flow
	Pool *pgxpool.Pool
	Town *town.Config
	// Know is the knowledge folder, written only through it (docs/design/knowledge.md).
	Know *know.Repo
	// Hook, when set, is called at named points of a workflow: tests use it to stop the core there.
	Hook func(point string)
	// Waits is the cache of open waits (waits.go).
	Waits Waits
	// Decide applies the overseer's answer to a proposal: the version active (approve) or rejected,
	// and its schedule. The API sets it.
	Decide func(ctx context.Context, kind, name string, version int, approve bool) error
	sched  sync.Mutex // one SyncSchedules at a time: each deletes what its own read did not see
}

// RegisterCore registers the core's workflows.
func (c *Core) RegisterCore(ctx dbos.Context) {
	dbos.RegisterWorkflow(ctx, c.schedule, dbos.WithWorkflowName(WfSchedule))
	dbos.RegisterWorkflow(ctx, c.probe, dbos.WithWorkflowName(WfProbe))
	dbos.RegisterWorkflow(ctx, c.work, dbos.WithWorkflowName(WfWork))
	dbos.RegisterWorkflow(ctx, c.citizen, dbos.WithWorkflowName(WfCitizen))
	dbos.RegisterWorkflow(ctx, c.proposal, dbos.WithWorkflowName(WfProposal))
	dbos.RegisterWorkflow(ctx, c.upkeep, dbos.WithWorkflowName(WfUpkeep))
	dbos.RegisterWorkflow(ctx, c.call, dbos.WithWorkflowName(WfCall))
	dbos.RegisterWorkflow(ctx, c.command, dbos.WithWorkflowName(WfCommand))
}
