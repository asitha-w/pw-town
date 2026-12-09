package api

import (
	"context"
	"testing"

	"github.com/asitha-w/pw-town/internal/flow"
)

// TestWorkStopWhileWaitingForAPlan: when the Mayor cannot plan, pw work stop ends the investigation
// waiting for a plan as one with no plan ends (stopped, no-plan), instead of asking for a plan again.
func TestWorkStopWhileWaitingForAPlan(t *testing.T) {
	l := startLiveTown(t)
	ctx := context.Background()
	startFakeSteps(t, l, func(in flow.StepIn, n int) flow.StepOut {
		return flow.StepOut{Outcome: "failed", Reason: "no-result"}
	})
	threadID, inv := openThread(t, l, "shop/stop")
	waitRow(t, l, threadID, "plan")
	if err := post(ctx, l.session, "/v1/investigations/"+inv+"/stop", nil, nil); err != nil {
		t.Fatal(err)
	}
	if out := awaitInvestigation(t, l.srv.Core.F.Ctx, inv); out.Outcome != "stopped" || out.Reason != "no-plan" {
		t.Fatalf("%+v", out)
	}
	var outcome, reason string
	if err := l.srv.Pool.QueryRow(ctx, `select outcome, stop_reason from town.investigations where id = $1`, inv).Scan(&outcome, &reason); err != nil ||
		outcome != "stopped" || reason != "no-plan" {
		t.Fatalf("investigation %s: %s %s %v", inv, outcome, reason, err)
	}
	if st := threadWork(t, l.srv, threadID); st != "idle" {
		t.Fatalf("thread state %s", st)
	}
}
