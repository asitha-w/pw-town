// Package flow is DBOS for the town: setup and shared names, the core's workflows (Threads'
// investigation, tool calls, watch ticks) and WaitForPerson, the one way a core
// workflow waits for a person.
package flow

import (
	"context"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"time"

	"github.com/dbos-inc/dbos-transact-golang/dbos"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/asitha-w/pw-town/internal/town"
)

// Options launch one DBOS process.
type Options struct {
	ExecutorID  string        // stable per runner instance
	Pool        *pgxpool.Pool // the core's pool, shared with its data source; or nil
	DatabaseURL string        // used when Pool is nil (runners connect as pw_dbos)
	Listen      []string      // the queues this process serves; the core passes [core]
	Town        *town.Config
	Register    func(dbos.Context) // registers this role's workflows
	Logger      *slog.Logger
}

// Flow is a launched DBOS process.
type Flow struct {
	Ctx    dbos.Context
	DS     *dbos.DataSource // town tables in workflow transactions (core only)
	Queues map[string]dbos.Queue
}

// Launch configures DBOS with the fixed version and executor id, registers workflows and queues,
// listens to exactly opts.Listen (DBOS wants this before Launch) and launches.
func Launch(ctx context.Context, o Options) (*Flow, error) {
	if o.Logger == nil {
		o.Logger = slog.New(slog.DiscardHandler)
	}
	cfg := dbos.Config{AppName: AppTown, ApplicationVersion: VersionTown, ExecutorID: o.ExecutorID,
		Logger: o.Logger, DatabaseURL: o.DatabaseURL, SystemDBPool: o.Pool, SchedulerPollingInterval: 5 * time.Second,
		SkipMigrations: o.Pool == nil} // only the core, which owns the database, migrates DBOS's schema
	// Not the caller's context: when that one ends (SIGTERM), DBOS would mark every running workflow
	// CANCELLED for good. Only Shutdown ends DBOS, which leaves them PENDING for the next start.
	dc, err := dbos.NewContext(context.WithoutCancel(ctx), cfg)
	if err != nil {
		return nil, fmt.Errorf("dbos: %w", err)
	}
	f := &Flow{Ctx: dc, Queues: map[string]dbos.Queue{}}
	if o.Pool != nil {
		if f.DS, err = dbos.NewDataSource(dc, o.Pool, dbos.WithDataSourceName("town")); err != nil {
			return nil, fmt.Errorf("dbos data source: %w", err)
		}
	}
	if o.Register != nil {
		o.Register(dc)
	}
	for _, q := range QueuesOf(o.Town) {
		qq, err := dbos.RegisterQueue(dc, q, QueueOptions(q, o.Town)...)
		if err != nil {
			return nil, fmt.Errorf("register queue %s: %w", q, err)
		}
		f.Queues[q] = qq
	}
	if len(o.Listen) == 0 {
		return nil, fmt.Errorf("a process must listen to at least one queue (an empty list means all)")
	}
	dbos.ListenQueues(dc, o.Listen...)
	if err := dbos.Launch(dc); err != nil {
		return nil, fmt.Errorf("dbos launch: %w", err)
	}
	return f, nil
}

// Shutdown stops DBOS.
func (f *Flow) Shutdown() { dbos.Shutdown(f.Ctx, 10*time.Second) }

// QueuesOf is every queue the town registers: the core queue, the built-in agents and watches
// queues and every one in town.yaml.
func QueuesOf(c *town.Config) []string {
	qs := []string{QueueCore, QueueAgents, QueueStaff, QueueWatches}
	if c != nil {
		qs = append(qs, c.Queues()...)
	}
	slices.Sort(qs)
	return slices.Compact(qs)
}

// QueueOptions are a queue's settings from town.yaml.
func QueueOptions(q string, c *town.Config) []dbos.QueueOption {
	opts := []dbos.QueueOption{dbos.WithQueueOnConflict(dbos.QueueConflictAlwaysUpdate)}
	switch {
	case q == QueueCore:
	case q == QueueAgents || strings.HasPrefix(q, AgentsPrefix):
		opts = append(opts, dbos.WithWorkerConcurrency(1))
	case q == QueueWatches:
		opts = append(opts, dbos.WithPartitionConcurrency(1), dbos.WithPriorityEnabled())
	}
	return append(opts, dbos.WithQueueBasePollingInterval(time.Second))
}
