package api

import (
	"context"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/asitha-w/pw-town/internal/api/client"
	"github.com/asitha-w/pw-town/internal/flow"
	"github.com/asitha-w/pw-town/internal/view"
)

// TestTownStopped: with the kill switch on, the header (on every tab) says the town is stopped, by
// whom and how to start it, and the Health tab's workflow counts show the work pw stop cancelled; pw start
// takes the banner away.
func TestTownStopped(t *testing.T) {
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
	part := func(name string) string {
		w := httptest.NewRecorder()
		view.New(l.srv, "test").Handler().ServeHTTP(w, httptest.NewRequest("GET", "http://127.0.0.1/townhall/part/"+name, nil))
		return w.Body.String()
	}
	var cancelled int
	for deadline := time.Now().Add(30 * time.Second); time.Now().Before(deadline); time.Sleep(200 * time.Millisecond) {
		e, err := l.srv.Workflows(ctx)
		if err != nil {
			t.Fatal(err)
		}
		cancelled = 0
		for _, r := range e.Workflows {
			cancelled += r.Cancelled
		}
		if cancelled > 0 {
			break
		}
	}
	// the header is the snapshot, kept for a second: read it once it is newer than the stop
	time.Sleep(hallCache + 100*time.Millisecond)
	line, err := l.srv.townLine(ctx, client.TownHall{})
	if b, h := part("header"), part("health"); err != nil || line.Stop == nil || line.Stop.By != "session" || cancelled == 0 ||
		!strings.Contains(b, "The town is stopped") || !strings.Contains(b, "<code>pw start</code>") || !strings.Contains(h, "<th>Cancelled</th>") {
		t.Fatalf("stopped: %+v %v, %d cancelled; header: %s; health: %s", line.Stop, err, cancelled, b, h)
	}
	if b := part("watches"); strings.Contains(b, "The town is stopped") {
		t.Fatalf("the banner is the header's, not each tab's: %s", b)
	}
	if err := post(ctx, l.session, "/v1/start", nil, nil); err != nil {
		t.Fatal(err)
	}
	time.Sleep(hallCache + 100*time.Millisecond)
	if b := part("header"); strings.Contains(b, "The town is stopped") {
		t.Fatalf("started, still stopped: %s", b)
	}
}
