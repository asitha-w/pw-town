package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/asitha-w/pw-town/internal/api/client"
	"github.com/asitha-w/pw-town/internal/town"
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
	if strings.Contains(out, "only a note") || strings.Join(asked, ",") != "GET /v1/townhall" {
		t.Errorf("a note in trouble, or asked %v", asked)
	}
}

// pw work log: the story in order, from a Work found by its id; a pruned Work says what is gone.
func TestWorkLog(t *testing.T) {
	at := time.Date(2026, 3, 1, 10, 0, 0, 0, time.Local)
	p := client.WorkPage{Work: client.WorkRow{ID: "work-7", Ref: "work_a1", Title: "The shop is slow"}, Pruned: true, Node: "work/work-7",
		Record: &client.Finished{Outcome: "answered"},
		Story: []client.StoryLine{{At: at, What: "start", Ref: "work-7", Text: "ask: The shop is slow"}, {At: at.Add(time.Minute), What: "asked", Ref: "item-4", Text: "May I restart?"},
			{At: at.Add(2 * time.Minute), What: "replied", Text: "yes"}, {At: at.Add(3 * time.Minute), What: "finished", Ref: "record-9", Text: "answered after 2 rounds", USD: 1.5}}}
	var asked []string
	out, err := runPw(t, serve(&asked, map[string]any{"/v1/id/work-7": client.IDRef{Ref: "work_a1"}, "/v1/work/work_a1": p}), "work", "log", "work-7")
	if err != nil {
		t.Fatal(err)
	}
	want := "work-7 · finished · The shop is slow\n" +
		"2026-03-01 10:00  start    work-7 ask: The shop is slow\n" +
		"2026-03-01 10:01  asked    item-4 May I restart?\n" +
		"2026-03-01 10:02  replied  yes\n" +
		"2026-03-01 10:03  finished record-9 answered after 2 rounds · $1.50\n"
	if !strings.HasPrefix(out, want) || !strings.Contains(out, "DBOS no longer keeps") || !strings.Contains(out, "pw know describe work/work-7") {
		t.Errorf("pw work log:\n%s\nwant\n%s", out, want)
	}
	if strings.Join(asked, ",") != "GET /v1/id/work-7,GET /v1/work/work_a1" {
		t.Errorf("asked %v", asked)
	}
}

// pw status: one line with what needs you, the Works live, today's spend and the stop; a town
// whose core does not answer is down.
func TestStatus(t *testing.T) {
	var asked []string
	srv := httptest.NewServer(serve(&asked, map[string]any{"/v1/townhall": hall()}))
	t.Setenv("PW_TOKEN", "x")
	t.Setenv("PW_CORE_URL", srv.URL)
	t.Chdir(t.TempDir())
	cl = nil
	t.Cleanup(func() { cl = nil })
	c := &town.Config{Name: "home"}
	if got := fetchStatus(context.Background(), c); got != "home · 1 need you · 1 Works live · $1.25 of $20.00 today (3 agent runs) · STOPPED" {
		t.Errorf("status %q", got)
	}
	srv.Close()
	if got := fetchStatus(context.Background(), c); got != "home · town down" {
		t.Errorf("status of a town down %q", got)
	}
}

// pw watch runs: a watch's runs from its records, newest first, with an error.
func TestWatchRuns(t *testing.T) {
	var asked []string
	rs := []client.WatchRun{{ID: "record-9", Kind: "tick", At: time.Now(), Version: 2, Outcome: "failed", Error: "kubectl: no context"},
		{ID: "record-8", Kind: "trial", At: time.Now(), Version: 2, Outcome: "ok", Findings: 3, Opened: 1, Resolved: 1}}
	out, err := runPw(t, serve(&asked, map[string]any{"/v1/defs/watch/pods/runs": rs}), "watch", "runs", "pods")
	if err != nil || !strings.Contains(out, "record-9 · tick v2 · failed · 0 findings") || !strings.Contains(out, "  error: kubectl: no context") ||
		!strings.Contains(out, "record-8 · trial v2 · ok · 3 findings, 1 new Works, 1 gone") {
		t.Errorf("pw watch runs: %v\n%s", err, out)
	}
}
