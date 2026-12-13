package main

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/asitha-w/pw-town/internal/api/client"
)

// serve answers each path with its value as JSON, and records the paths asked.
func serve(asked *[]string, bodies map[string]any) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		*asked = append(*asked, r.Method+" "+r.URL.Path)
		b, ok := bodies[r.URL.Path]
		if !ok {
			w.WriteHeader(http.StatusNotFound)
			w.Write([]byte(`{"error": "no such route"}`))
			return
		}
		json.NewEncoder(w).Encode(b)
	}
}

func hall() client.Hall {
	at := time.Now().Add(-time.Minute)
	return client.Hall{
		Town: client.TownLine{Name: "home", Health: "degraded", Seen: 1, Runners: 2, TodayUSD: 1.25, LimitUSD: 20, Runs: 3, NeedYou: 1, Works: 1,
			Stop: &client.Stopped{By: "session", Since: at}},
		Inbox: []client.Item{{Wait: client.Wait{Item: "item-4", Work: "work_a1", Question: "May I restart\nthe shop?", Options: []string{"yes", "no"}, Since: at},
			WorkID: "work-7", Replies: []string{"pw reply item-4 yes", "pw reply item-4 no"}}},
		Problems: []client.Problem{{ID: "runner-missing", Subject: "deep-1", Severity: "broken", Title: "A runner is missing", Fix: "pw up"},
			{ID: "note-x", Severity: "note", Title: "only a note"}},
		Works: []client.WorkRow{{ID: "work-7", Phase: "running", Round: 2, SpentUSD: 0.5, Theme: "shop", Title: "The shop is slow",
			Runs: []client.RunRow{{ID: "run-12", Step: "logs", Profile: "deep", Status: "running", Turns: 4, CostUSD: 0.1, Last: "kubectl get pods", Started: at}}}},
	}
}

// pw now: what needs the overseer with its exact replies, the trouble (not the notes), the runs
// going and the live Works, after the town line with today's spend and the stop.
func TestNow(t *testing.T) {
	var asked []string
	out, err := runPw(t, serve(&asked, map[string]any{"/v1/townhall": hall()}), "now")
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"home · degraded · 1/2 runners · $1.25 of $20.00 today (3 agent runs)", "STOPPED since", "Needs you (1)",
		"item-4 · work-7 · ", "May I restart the shop?", "    pw reply item-4 yes\n    pw reply item-4 no", "Trouble (1)", "broken runner-missing deep-1: A runner is missing",
		"run-12 work-7 · step logs (deep) running · 4 turns · $0.10", "last: kubectl get pods", "Live Works (1)", "work-7 · running · round 2 · $0.50 · 0 waits · shop"} {
		if !strings.Contains(out, want) {
			t.Errorf("pw now lacks %q:\n%s", want, out)
		}
	}
	if !strings.Contains(out, "The town's page: http://127.0.0.1:") {
		t.Errorf("pw now lacks the page's link:\n%s", out)
	}
	if strings.Contains(out, "only a note") || strings.Join(asked, ",") != "GET /v1/townhall" {
		t.Errorf("a note in trouble, or asked %v", asked)
	}
}

// pw now --line: one line with what needs you, the trouble, the Works live, today's spend and the
// stop, in pw now's words; a town whose core does not answer is down.
func TestNowLine(t *testing.T) {
	var asked []string
	out, err := runPw(t, serve(&asked, map[string]any{"/v1/townhall": hall()}), "now", "--line")
	if err != nil || out != "home · 1 need you · 1 trouble · 1 Works live · $1.25 of $20.00 today (3 agent runs) · STOPPED\n" {
		t.Errorf("pw now --line: %q %v", out, err)
	}
	h := hall() // nothing waits on the overseer, one connection fails: trouble, not need you
	h.Town.NeedYou, h.Town.Stop, h.Inbox = 0, nil, nil
	h.Problems = []client.Problem{{ID: "connection-failing", Subject: "connection:grafana", Severity: "broken", Title: "Network error"}}
	if out, err = runPw(t, serve(&asked, map[string]any{"/v1/townhall": h}), "now", "--line"); err != nil || !strings.HasPrefix(out, "home · 0 need you · 1 trouble · 1 Works live") {
		t.Errorf("pw now --line with a failing connection: %q %v", out, err)
	}
	if out, err = runPw(t, serve(&asked, map[string]any{"/v1/townhall": h}), "now"); err != nil || !strings.Contains(out, "Needs you (0)") || !strings.Contains(out, "Trouble (1)") {
		t.Errorf("pw now with a failing connection: %q %v", out, err)
	}
	out, err = runPw(t, answer(http.StatusServiceUnavailable, `{"error": "down"}`), "now", "--line")
	if err != nil || out != "the town · town down\n" {
		t.Errorf("pw now --line of a town down: %q %v", out, err)
	}
}
