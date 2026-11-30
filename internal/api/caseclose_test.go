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

// B1: pw case close on a Case whose investigation waits on you ends the investigation (stop
// reason cancelled), withdraws the row it waits on and cancels its workflow.
func TestCaseCloseEndsInvestigation(t *testing.T) {
	l := startLiveTown(t)
	ctx := context.Background()
	startFakeSteps(t, l, func(in flow.StepIn, n int) flow.StepOut {
		switch {
		case in.Role == "mayor" && promptKind(in.Prompt) == ":plan":
			return flow.StepOut{Outcome: "result", Result: json.RawMessage(`{"plan": {"goal": "g", "steps": [{"id": "A", "do": "agent", "prompt": "look"}]}}`)}
		case in.Role == "mayor": // another round, which waits on you (autonomy extension)
			return result(map[string]any{"verdict": "more", "why": "w", "steps": []map[string]any{{"id": "D", "do": "agent", "prompt": "events"}}})
		}
		return finding("pods are fine", 0.9)
	})
	caseID, inv := openCase(t, l, "shop/close")
	row := waitRow(t, l, caseID, "plan")
	// pw case open --ask on the key of a Case with a running investigation says the ask started nothing
	var again Case
	if err := post(ctx, l.session, "/v1/cases", map[string]string{"key": "shop/close", "title": "t", "ask": "and the db?"}, &again); err != nil ||
		again.ID != caseID || !strings.Contains(again.Note, "pw case say "+caseID) {
		t.Fatalf("open --ask on a running Case: %+v %v", again, err)
	}
	if err := post(ctx, l.session, "/v1/cases/"+caseID+"/close", map[string]string{}, nil); err != nil {
		t.Fatal(err)
	}
	var outcome, reason, state string
	l.srv.Pool.QueryRow(ctx, `select coalesce(outcome, ''), coalesce(stop_reason, '') from town.investigations where id = $1`, inv).Scan(&outcome, &reason)
	l.srv.Pool.QueryRow(ctx, `select state from town.inbox where id = $1`, row.ID).Scan(&state)
	if outcome != "stopped" || reason != "cancelled" || state != "withdrawn" {
		t.Errorf("investigation %q %q, plan row %q", outcome, reason, state)
	}
	for deadline := time.Now().Add(30 * time.Second); ; time.Sleep(100 * time.Millisecond) {
		h, _ := dbos.RetrieveWorkflow[flow.InvestigationOut](l.srv.Core.F.Ctx, inv)
		st, err := h.GetStatus()
		if err == nil && st.Status == dbos.WorkflowStatusCancelled {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("workflow %s: %+v %v", inv, st, err)
		}
	}
}
