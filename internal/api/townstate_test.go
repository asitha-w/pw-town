package api

import (
	"context"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/asitha-w/pw-town/internal/flow"
	"github.com/asitha-w/pw-town/internal/view"
)

// TestTownStateStopped: with the kill switch on, the Town State tab says the town is stopped, by
// whom and how to start it, and counts the work pw stop cancelled; pw start takes the line away.
func TestTownStateStopped(t *testing.T) {
	l := startLiveTown(t)
	ctx := context.Background()
	release := make(chan struct{})
	t.Cleanup(func() { close(release) })
	startFakeSteps(t, l, func(in flow.StepIn, n int) flow.StepOut {
		if promptKind(in.Prompt) == ":plan" {
			return quickInvestigation(in, n)
		}
		select { // a worker that runs until the town is stopped
		case <-release:
		case <-time.After(60 * time.Second):
		}
		return finding("x", 0.9)
	})
	_, inv := openThread(t, l, "ask/stop")
	for deadline := time.Now().Add(30 * time.Second); ; time.Sleep(100 * time.Millisecond) {
		var n int
		l.srv.Pool.QueryRow(ctx, `select count(*) from town.tasks where investigation = $1 and state = 'running' and step <> 'mayor'`, inv).Scan(&n)
		if n > 0 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the worker never ran")
		}
	}
	if err := post(ctx, l.session, "/v1/stop", map[string]bool{}, nil); err != nil {
		t.Fatal(err)
	}
	part := func() string {
		w := httptest.NewRecorder()
		view.New(l.srv, "test").Handler().ServeHTTP(w, httptest.NewRequest("GET", "http://127.0.0.1/townhall/part/town-state", nil))
		return w.Body.String()
	}
	var cancelled int
	for deadline := time.Now().Add(30 * time.Second); time.Now().Before(deadline); time.Sleep(200 * time.Millisecond) {
		ts, err := l.srv.TownState(ctx)
		if err != nil {
			t.Fatal(err)
		}
		cancelled = 0
		for _, r := range ts.Workflows {
			cancelled += r.Cancelled
		}
		if ts.Stopped != nil && ts.Stopped.By == "session" && cancelled > 0 {
			break
		}
	}
	if b := part(); cancelled == 0 || !strings.Contains(b, "The town is stopped") || !strings.Contains(b, "<code>pw start</code>") ||
		!strings.Contains(b, "<th>Cancelled</th>") {
		t.Fatalf("stopped: %d cancelled; part: %s", cancelled, b)
	}
	if err := post(ctx, l.session, "/v1/start", nil, nil); err != nil {
		t.Fatal(err)
	}
	if b := part(); strings.Contains(b, "The town is stopped") {
		t.Fatalf("started, still stopped: %s", b)
	}
}
