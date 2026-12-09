package main

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/asitha-w/pw-town/internal/api/client"
)

// TestNowPrintsTheSnapshotInOrder: Needs you before Problems before notes, each with its id,
// what it asks and its command;
// agent text loses its control characters.
func TestNowPrintsTheSnapshotInOrder(t *testing.T) {
	now := time.Now()
	th := client.TownHall{Town: client.TownLine{Name: "home", Health: "degraded", NeedYou: 1},
		Attention: []client.Attention{
			{ID: "item-1", Short: "item-9", Severity: "blocked", Title: "Approval: watch pods v2", Ask: "watch pods v2", Command: "pw watch approve pods", ByOverseer: true, Since: now},
			{ID: "watch-failing:watch:w", Severity: "degraded", Title: "Watch w is failing", Command: "pw watch show w", Since: now},
			{ID: "item-2", Severity: "note", Title: "Advice from the Doctor", Command: "pw inbox done item-2", Since: now}},
		Agents: client.Agents{Running: 1, Rows: []client.AgentRow{{Task: "ik1.v1.a.1", Kind: "step", State: "running", Started: now,
			Last: "pw x kubectl \x1b[31mred\x1b[0m"}}},
		Threads: []client.ThreadRow{{ID: "th-health", Title: "Town Health", State: "live", Work: "idle"}}}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/townhall" {
			http.NotFound(w, r)
			return
		}
		json.NewEncoder(w).Encode(th)
	}))
	defer srv.Close()
	t.Setenv("PW_CORE_URL", srv.URL)
	t.Setenv("PW_TOKEN", "pwm_test")
	out, _ := runPW(t, "now")
	order := []string{"home · degraded", "Needs you (1)", "item-9 · Approval: watch pods v2  [item-1]", "asks: watch pods v2", "on your word: pw watch approve pods", "Problems (1)",
		"through your session: pw watch show w", "Notes (1)", "Agents (1 running", "Threads (1)"}
	at := 0
	for _, s := range order {
		i := strings.Index(out[at:], s)
		if i < 0 {
			t.Fatalf("%q not after position %d in:\n%s", s, at, out)
		}
		at += i
	}
	if strings.Contains(out, "\x1b") {
		t.Errorf("a control character reached the terminal:\n%q", out)
	}
}

func runPW(t *testing.T, args ...string) (string, time.Duration) {
	t.Helper()
	cl = nil
	root := newRoot()
	var out bytes.Buffer
	root.SetOut(&out)
	root.SetErr(&out)
	root.SetArgs(args)
	start := time.Now()
	if err := root.Execute(); err != nil {
		t.Fatalf("pw %v: %v", args, err)
	}
	return out.String(), time.Since(start)
}
