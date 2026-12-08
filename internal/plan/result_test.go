package plan_test

import (
	"strings"
	"testing"

	"github.com/asitha-w/pw-town/internal/plan"
)

func TestCheckResult(t *testing.T) {
	c := plan.Cited{Calls: map[string]bool{"call-1": true}, Node: func(id string) bool { return id == "system/shop" }}
	ok := `{"finding": "revision 14 changed the config map", "evidence": [{"call": "call-1", "note": "rollout history"}, {"node": "system/shop", "note": "owner"}], "confidence": 0.8}`
	r, err := plan.CheckResult([]byte(ok), c)
	if err != nil || r.Confidence != 0.8 || len(r.Evidence) != 2 {
		t.Fatalf("good result: %v %+v", err, r)
	}
	bad := []struct{ name, raw, want string }{
		{"no evidence", `{"finding": "f", "evidence": [], "confidence": 0.5}`, "no evidence"},
		{"call of another task", `{"finding": "f", "evidence": [{"call": "call-9", "note": "n"}], "confidence": 0.5}`, "not a call of this task"},
		{"unknown node", `{"finding": "f", "evidence": [{"node": "system/x", "note": "n"}], "confidence": 0.5}`, "no node"},
		{"both", `{"finding": "f", "evidence": [{"call": "call-1", "node": "system/shop", "note": "n"}], "confidence": 0.5}`, "exactly one"},
		{"no note", `{"finding": "f", "evidence": [{"call": "call-1"}], "confidence": 0.5}`, "note must be"},
		{"confidence", `{"finding": "f", "evidence": [{"call": "call-1", "note": "n"}], "confidence": 2}`, "confidence"},
		{"empty finding", `{"finding": " ", "evidence": [{"call": "call-1", "note": "n"}], "confidence": 0.5}`, "finding must be"},
		{"v1 shape", `{"claim": "f", "evidence": [], "confidence": 0.5}`, "unknown field"},
		{"too long", `{"finding": "` + strings.Repeat("x", 2001) + `", "evidence": [{"call": "call-1", "note": "n"}], "confidence": 0.5}`, "finding must be"},
	}
	for _, b := range bad {
		if _, err := plan.CheckResult([]byte(b.raw), c); err == nil || !strings.Contains(err.Error(), b.want) {
			t.Errorf("%s: got %v, want %q", b.name, err, b.want)
		}
	}
}

func TestCheckTurn(t *testing.T) {
	cfg, c := testTown(), plan.Cited{Calls: map[string]bool{"call-1": true}}
	good := []string{
		`{"plan": {"goal": "g", "steps": [{"id": "A", "do": "agent", "prompt": "p", "agent": {"model": "haiku"}}]}}`,
		`{"verdict": "answer", "answer": "a typo in DB_HOST", "evidence": [{"call": "call-1", "note": "n"}], "playbook": {"none": "a one-off question"}, "action": "none"}`,
		`{"verdict": "answer", "answer": "Merge shop#12: it fixes the config\n\nwhy", "action": "merge", "evidence": [{"call": "call-1", "note": "n"}], "playbook": {"none": "x"}}`,
		`{"verdict": "more", "steps": [{"id": "B", "do": "ask", "question": "q"}], "why": "need the window"}`,
		`{"verdict": "ask", "question": "was there a change?", "why": "two causes fit"}`,
	}
	for _, g := range good {
		if _, err := plan.CheckTurn([]byte(g), cfg, c); err != nil {
			t.Errorf("%s: %v", g, err)
		}
	}
	bad := []struct{ raw, want string }{
		{`{"plan": {"goal": "g", "steps": [{"id": "A", "do": "agent", "prompt": "p", "agent": "hacker"}]}}`, "no agent profile"},
		{`{"verdict": "answer", "answer": "x", "evidence": []}`, "no evidence"},
		{`{"verdict": "answer", "answer": "x", "evidence": [{"call": "call-1", "note": "n"}]}`, "say what the town learned"},
		{`{"verdict": "answer", "answer": "x", "evidence": [{"call": "call-1", "note": "n"}], "playbook": {"note": "fine"}}`, "give its id"},
		{`{"verdict": "more", "steps": [{"id": "B", "do": "ask", "question": "q"}], "why": "w", "playbook": {"none": "x"}}`, "goes with an answer"},
		{`{"verdict": "answer", "answer": "x", "evidence": [{"call": "call-1", "note": "n"}], "playbook": {"none": "x"}}`, "action: none when"},
		{`{"verdict": "answer", "answer": "x", "action": "info", "evidence": [{"call": "call-1", "note": "n"}], "playbook": {"none": "x"}}`, "action: none when"},
		{`{"verdict": "answer", "answer": "the PR is ready", "action": "merge", "evidence": [{"call": "call-1", "note": "n"}], "playbook": {"none": "x"}}`, "first line"},
		{`{"verdict": "more", "steps": []}`, "more needs"},
		{`{"verdict": "maybe"}`, "verdict must be"},
		{`{"plan": {"goal": "g", "steps": [{"id": "A", "do": "ask", "question": "q"}]}, "verdict": "ask"}`, "not both"},
	}
	for _, b := range bad {
		if _, err := plan.CheckTurn([]byte(b.raw), cfg, c); err == nil || !strings.Contains(err.Error(), b.want) {
			t.Errorf("%s: got %v, want %q", b.raw, err, b.want)
		}
	}
}
