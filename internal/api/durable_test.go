package api

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/asitha-w/pw-town/internal/flow"
)

// A runner that dies mid-step: the step runs once more when its runner comes back, and nothing
// else is paid for again. The Mayor's plan, made before the death, is not asked for a second time.
// (A core that dies mid-investigation: TestInvestigation.)
func TestRunnerDiesMidStep(t *testing.T) {
	l := startLiveTown(t)
	started, release := make(chan struct{}), make(chan struct{})
	t.Cleanup(func() { close(release) })
	script := func(block bool) func(in flow.StepIn, n int) flow.StepOut {
		return func(in flow.StepIn, n int) flow.StepOut {
			switch {
			case in.Role == "mayor" && promptKind(in.Prompt) == ":plan":
				return flow.StepOut{Outcome: "result", Result: json.RawMessage(`{"plan": {"goal": "g", "steps": [{"id": "A", "do": "agent", "prompt": "look"}]}}`)}
			case in.Role == "mayor":
				return result(map[string]any{"verdict": "answer", "answer": "found it", "evidence": []map[string]string{{"node": "system/shop", "note": "n"}}})
			case block && strings.HasSuffix(in.Task, ".A.1"):
				close(started)
				<-release // the runner dies here
			}
			return finding("seen", 0.9)
		}
	}
	before := startFakeSteps(t, l, script(true))
	_, id := openThread(t, l, "shop/runner")
	select {
	case <-started:
	case <-time.After(60 * time.Second):
		t.Fatal("step A never started")
	}
	before.f.Shutdown()
	after := startFakeSteps(t, l, script(false)) // the same runner, back: DBOS recovers its step
	if out := awaitInvestigation(t, l.srv.Core.F.Ctx, id); out.Outcome != "answered" {
		t.Fatalf("outcome %+v", out)
	}
	plan := id + ".mayor.1"
	if before.runs[plan] != 1 || after.runs[plan] != 0 || after.runs[id+".A.1"] != 1 {
		t.Fatalf("before %v, after %v", before.runs, after.runs)
	}
}
