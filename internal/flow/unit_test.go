package flow

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/dbos-inc/dbos-transact-golang/dbos"

	"github.com/asitha-w/pw-town/internal/store/storetest"
	"github.com/asitha-w/pw-town/internal/town"
)

// gapped takes n steps with a Recv after the second that finds its message waiting, so it skips
// its timeout's step and leaves a gap in the step ids.
func gapped(ctx dbos.Context, n int) (int, error) {
	wf, _ := dbos.GetWorkflowID(ctx)
	for i := range n {
		if i == 2 {
			if err := dbos.Send(ctx, wf, "x", "t"); err != nil {
				return 0, err
			}
			if _, err := dbos.Recv[string](ctx, "t", time.Minute); err != nil {
				return 0, err
			}
		}
		if _, err := dbos.RunAsStep(ctx, func(context.Context) (int, error) { return i, nil }, dbos.WithStepName(fmt.Sprint("s", i))); err != nil {
			return 0, err
		}
	}
	return dbos.GetStepID(ctx)
}

// TestStepStart: the start of one step, read by offset, is the start of the step of that id in
// DBOS's full list, near the first step, past the gap and far into a long workflow, also when
// more ids were skipped than it looks back over; an id with no step (the skipped timeout) has none.
func TestStepStart(t *testing.T) {
	pool, _ := storetest.New(t)
	cfg := town.Defaults()
	f, err := Launch(context.Background(), Options{ExecutorID: "core", Pool: pool, Listen: []string{QueueCore}, Town: &cfg,
		Register: func(ctx dbos.Context) { dbos.RegisterWorkflow(ctx, gapped, dbos.WithWorkflowName("gapped")) }})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(f.Shutdown)
	h, err := dbos.Enqueue[int](f.Ctx, QueueCore, "gapped", 150)
	if err != nil {
		t.Fatal(err)
	}
	last, err := h.GetResult(dbos.WithHandleTimeout(30 * time.Second))
	if err != nil {
		t.Fatal(err)
	}
	all, err := dbos.GetWorkflowSteps(f.Ctx, h.GetWorkflowID(), dbos.WithStepsLoadOutput(false))
	if err != nil || len(all) != last {
		t.Fatalf("%d steps for ids 0..%d (one skipped): %v", len(all), last, err)
	}
	start := map[int]time.Time{}
	for _, s := range all {
		start[s.StepID] = s.StartedAt
	}
	defer func(n int) { stepGaps = n }(stepGaps)
	for _, stepGaps = range []int{64, 0} { // 0: every id past the gap is read from the full list
		for _, id := range []int{0, 2, 3, 4, 5, 70, last - 1, last} {
			if got := stepStart(f.Ctx, h.GetWorkflowID(), id); !got.Equal(start[id]) {
				t.Errorf("gaps %d, step %d: started %v, DBOS lists %v", stepGaps, id, got, start[id])
			}
		}
	}
}
