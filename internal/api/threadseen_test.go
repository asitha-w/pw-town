package api

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/dbos-inc/dbos-transact-golang/dbos"

	"github.com/asitha-w/pw-town/internal/flow"
)

// pw thread seen (and its alias close) on a Thread whose investigation waits on you marks the Thread
// seen and leaves the work alone: the plan row it waits on stays open, the investigation runs on.
func TestThreadSeenLeavesWorkAlone(t *testing.T) {
	l := startLiveTown(t)
	ctx := context.Background()
	startFakeSteps(t, l, func(in flow.StepIn, n int) flow.StepOut {
		switch {
		case in.Kind == "mayor" && promptKind(in.Prompt) == ":plan":
			return flow.StepOut{Outcome: "result", Result: json.RawMessage(`{"plan": {"goal": "g", "steps": [{"id": "A", "do": "agent", "prompt": "look"}]}}`)}
		case in.Kind == "mayor": // another round, which waits on you (autonomy extension)
			return result(map[string]any{"verdict": "more", "why": "w", "steps": []map[string]any{{"id": "D", "do": "agent", "prompt": "events"}}})
		}
		return finding("pods are fine", 0.9)
	})
	threadID, inv := openThread(t, l, "shop/seen")
	row := waitRow(t, l, threadID, "plan")
	// pw thread open --ask on the key of a Thread with a running investigation says the ask started nothing
	var again Thread
	if err := post(ctx, l.session, "/v1/threads", map[string]string{"key": "shop/seen", "title": "t", "ask": "and the db?"}, &again); err != nil ||
		again.ID != threadID || !strings.Contains(again.Note, "pw thread say "+threadID) {
		t.Fatalf("open --ask on a running Thread: %+v %v", again, err)
	}
	var seen Thread
	if err := post(ctx, l.session, "/v1/threads/"+threadID+"/seen", map[string]string{}, &seen); err != nil {
		t.Fatal(err)
	}
	if !seen.Seen || seen.State != "live" || seen.Work != "waiting" {
		t.Fatalf("after seen: %+v", seen)
	}
	var outcome *string
	var state string
	l.srv.Pool.QueryRow(ctx, `select outcome from town.investigations where id = $1`, inv).Scan(&outcome)
	l.srv.Pool.QueryRow(ctx, `select state from town.inbox where id = $1`, row.ID).Scan(&state)
	if outcome != nil || state != "open" {
		t.Errorf("investigation outcome %v, plan row %q: seeing a Thread stopped its work", outcome, state)
	}
	h, _ := dbos.RetrieveWorkflow[flow.InvestigationOut](l.srv.Core.F.Ctx, inv)
	if st, err := h.GetStatus(); err != nil || st.Status == dbos.WorkflowStatusCancelled {
		t.Fatalf("workflow %s: %+v %v", inv, st, err)
	}
	// seeing it again changes nothing
	var twice Thread
	if err := post(ctx, l.session, "/v1/threads/"+threadID+"/seen", map[string]string{}, &twice); err != nil || !twice.Seen ||
		!twice.SeenAt.Equal(*seen.SeenAt) {
		t.Fatalf("seen twice: %+v %v", twice, err)
	}
}
