package api

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/dbos-inc/dbos-transact-golang/dbos"

	"github.com/asitha-w/pw-town/internal/flow"
)

// A step past its deadline (its runner never answers) fails as "deadline", is retried once, and the
// investigation goes on to an answer instead of waiting for good.
func TestStepDeadline(t *testing.T) {
	was := flow.StepDeadline
	flow.StepDeadline = 2 * time.Second
	t.Cleanup(func() { flow.StepDeadline = was })
	l := startLiveTown(t)
	ctx := context.Background()
	startFakeSteps(t, l, func(in flow.StepIn, n int) flow.StepOut {
		switch {
		case in.Kind == "mayor" && promptKind(in.Prompt) == ":plan":
			return flow.StepOut{Outcome: "result", Result: json.RawMessage(`{"plan": {"goal": "g", "steps": [{"id": "A", "do": "agent", "prompt": "look"}]}}`)}
		case in.Kind == "mayor":
			return result(map[string]any{"verdict": "answer", "answer": "found it", "evidence": []map[string]string{{"node": "system/shop", "note": "n"}}})
		case strings.HasSuffix(in.Task, ".A.1"):
			time.Sleep(6 * time.Second) // a runner that never answers in time
		}
		return finding("seen", 0.9)
	})
	_, id := openThread(t, l, "shop/deadline")
	if out := awaitInvestigation(t, l.srv.Core.F.Ctx, id); out.Outcome != "answered" {
		t.Fatalf("outcome %+v", out)
	}
	var state, reason string
	if err := l.srv.Pool.QueryRow(ctx, `select state, coalesce(fail_reason, '') from town.tasks where id = $1`, id+".A.1").Scan(&state, &reason); err != nil ||
		state != "failed" || reason != "deadline" {
		t.Fatalf("A.1 %s/%s: %v", state, reason, err)
	}
	ws, err := dbos.ListWorkflows(l.srv.Core.F.Ctx, dbos.WithFilterAttributes(map[string]any{"investigation": id, "step": "A"}))
	if err != nil || len(ws) != 2 {
		t.Fatalf("DBOS lists %d workflows of step A by its attributes: %v", len(ws), err)
	}
}
