package api

import (
	"context"
	"testing"

	"github.com/asitha-w/pw-town/internal/flow"
)

// B2: when the Mayor cannot plan, pw plan stop on the first-plan row ends the investigation
// instead of asking for a plan again.
func TestPlanStopOnFirstPlan(t *testing.T) {
	l := startLiveTown(t)
	ctx := context.Background()
	startFakeSteps(t, l, func(in flow.StepIn, n int) flow.StepOut {
		return flow.StepOut{Outcome: "failed", Reason: "no-result"}
	})
	threadID, inv := openThread(t, l, "shop/stop")
	waitRow(t, l, threadID, "plan")
	if err := post(ctx, l.session, "/v1/investigations/"+inv+"/plan", map[string]string{"text": "stop"}, nil); err != nil {
		t.Fatal(err)
	}
	if out := awaitInvestigation(t, l.srv.Core.F.Ctx, inv); out.Outcome != "stopped" || out.Reason != "no-plan" {
		t.Fatalf("%+v", out)
	}
}
