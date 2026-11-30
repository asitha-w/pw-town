package flow

import (
	"context"
	"testing"
	"time"

	"github.com/dbos-inc/dbos-transact-golang/dbos"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/asitha-w/pw-town/internal/store/storetest"
	"github.com/asitha-w/pw-town/internal/town"
)

func probe(ctx dbos.Context, _ string) (string, error) { return dbos.GetExecutorID(ctx), nil }

func reg(ctx dbos.Context) { dbos.RegisterWorkflow(ctx, probe, dbos.WithWorkflowName("probe")) }

// TestRouting launches a core and two runners in one process: work
// goes only to the process that listens to its queue, and work on an unserved queue waits.
func TestRouting(t *testing.T) {
	pool, url := storetest.New(t)
	ctx := context.Background()
	cfg := town.Defaults()
	cfg.Runners = []town.Runner{
		{Name: "workers", Where: "docker", Serves: []string{"agents:staff", "agents:deep"}},
		{Name: "local", Where: "local", Serves: []string{"agents", "watches"}},
	}
	launch := func(o Options) *Flow {
		o.Town, o.Register = &cfg, reg
		f, err := Launch(ctx, o)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(f.Shutdown)
		return f
	}
	core := launch(Options{ExecutorID: "core", Pool: pool, Listen: []string{QueueCore}})
	launch(Options{ExecutorID: "workers-1", DatabaseURL: url, Listen: []string{QueueAgents}})
	launch(Options{ExecutorID: "local-1", DatabaseURL: url, Listen: []string{QueueStaff}})

	run := func(queue string, opts ...dbos.EnqueueOption) string {
		h, err := dbos.Enqueue[string](core.Ctx, queue, "probe", "x", opts...)
		if err != nil {
			t.Fatal(err)
		}
		got, err := h.GetResult(dbos.WithHandleTimeout(20 * time.Second))
		if err != nil {
			t.Fatalf("%s: %v", queue, err)
		}
		return got
	}
	if got := run(QueueAgents); got != "workers-1" {
		t.Errorf("agents ran on %s", got)
	}
	if got := run(QueueStaff); got != "local-1" {
		t.Errorf("agents:staff ran on %s", got)
	}
	h, err := dbos.Enqueue[string](core.Ctx, "agents:deep", "probe", "x")
	if err != nil {
		t.Fatal(err)
	}
	time.Sleep(3 * time.Second)
	st, err := h.GetStatus()
	if err != nil || st.Status != dbos.WorkflowStatusEnqueued {
		t.Fatalf("agents:deep: %v %v; want ENQUEUED", st.Status, err)
	}
}

func waiter(ctx dbos.Context, _ string) (string, error) {
	return dbos.Recv[string](ctx, "go", 10*time.Minute)
}

// TestStopKeepsWaitingWorkflows: stopping a process the way pw core and pw runner stop (their
// signal context ends, then Shutdown) leaves a workflow that waits PENDING, so the next start
// recovers it. Found in the first run with real Claude: pw down cancelled a waiting investigation.
func TestStopKeepsWaitingWorkflows(t *testing.T) {
	pool, url := storetest.New(t)
	look, err := pgxpool.New(context.Background(), url) // Shutdown closes the core's pool
	if err != nil {
		t.Fatal(err)
	}
	defer look.Close()
	cfg := town.Defaults()
	ctx, stop := context.WithCancel(context.Background())
	f, err := Launch(ctx, Options{ExecutorID: "core", Pool: pool, Listen: []string{QueueCore}, Town: &cfg,
		Register: func(c dbos.Context) { dbos.RegisterWorkflow(c, waiter, dbos.WithWorkflowName("waiter")) }})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := dbos.RunWorkflow(f.Ctx, waiter, "x", dbos.WithWorkflowID("w1"), dbos.WithQueue(f.Queues[QueueCore])); err != nil {
		t.Fatal(err)
	}
	for deadline := time.Now().Add(20 * time.Second); ; time.Sleep(50 * time.Millisecond) { // dequeued and started: it waits in Recv
		var status string
		look.QueryRow(context.Background(), `select status from dbos.workflow_status where workflow_uuid = 'w1'`).Scan(&status)
		if status == "PENDING" {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("w1 never started: %s", status)
		}
	}
	stop()
	f.Shutdown()
	var status string
	if err := look.QueryRow(context.Background(), `select status from dbos.workflow_status where workflow_uuid = 'w1'`).Scan(&status); err != nil || status != "PENDING" {
		t.Fatalf("after a stop the waiting workflow is %s (%v); want PENDING", status, err)
	}
}
