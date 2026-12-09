package api

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/asitha-w/pw-town/internal/api/client"
	"github.com/asitha-w/pw-town/internal/flow"
	"github.com/asitha-w/pw-town/internal/know"
	"github.com/asitha-w/pw-town/internal/town"
)

// TestNormalDay walks a normal day with fake steps for claude: a watch's finding opens a
// Thread; the responder's investigation runs a worker whose prompt carries the respond text and what
// Town knowledge holds about system/shop (the watch's nodes:); the judge answers; the answer lands on
// system/shop's log; the watch stops printing the key, the signal clears and you close the Thread.
func TestNormalDay(t *testing.T) {
	l := startLiveTown(t, func(c *town.Config) {
		c.Runners = append(c.Runners, town.Runner{Name: "watcher", Where: "docker", Serves: []string{"watches"}, ExecutorIDs: []string{"runner-x1"}})
	})
	ctx := context.Background()
	pool := l.srv.Pool
	if _, err := know.Create(ctx, pool, know.Human, client.KnowNew{Type: "system", Slug: "shop", Title: "shop",
		State: "the web config map is edited by hand"}); err != nil {
		t.Fatal(err)
	}
	const found = "the 10:02 deploy changed the config map; the new key is misspelt"
	startFakeSteps(t, l, func(in flow.StepIn, n int) flow.StepOut {
		switch {
		case in.Kind == "mayor":
			return result(map[string]any{"verdict": "answer", "answer": found, "evidence": []map[string]string{{"node": "system/shop", "note": "n"}}})
		case !strings.Contains(in.Prompt, "Find why the pod crash loops") || !strings.Contains(in.Prompt, "edited by hand"):
			return flow.StepOut{Outcome: "failed", Reason: "the worker's prompt lacks the respond text or the knowledge: " + in.Prompt}
		}
		return finding(found, 0.9)
	})
	out := filepath.Join(t.TempDir(), "out")
	addWatch(t, l, "crashloops", 1, "active", fmt.Sprintf("#!/bin/sh\n# pw-watch: crashloops\n# every: 1m\n# nodes: system/shop\n"+
		"# respond: \"Find why the pod crash loops: its logs, its events, the last rollout. Change nothing.\"\ncat %s\n", out))
	os.WriteFile(out, []byte(`{"key": "crashloop/shop/web", "summary": "CrashLoopBackOff, 14 restarts"}`+"\n"), 0o644)
	tick(t, l, flow.WatchTickIn{Name: "crashloops", Kind: "tick"})
	var threadID, inv, route string
	if err := pool.QueryRow(ctx, `select t.id, t.investigation, i.route from town.threads t join town.investigations i on i.id = t.investigation
		where t.key = 'crashloop/shop/web'`).Scan(&threadID, &inv, &route); err != nil || route != "responder" {
		t.Fatalf("thread %s, investigation %s, route %q: %v", threadID, inv, route, err)
	}
	if o := awaitInvestigation(t, l.srv.Core.F.Ctx, inv); o.Outcome != "answered" {
		t.Fatalf("outcome %+v", o)
	}
	var state, answer string
	pool.QueryRow(ctx, `select work, coalesce(answer, '') from town.threads where id = $1`, threadID).Scan(&state, &answer)
	es, _ := know.Entries(ctx, pool, "system/shop", "log", 0)
	if state != "idle" || answer != found || len(es) != 1 || es[0].By != flow.Producer || !strings.Contains(es[0].Text, found) {
		t.Fatalf("thread %s %q; system/shop log %+v", state, answer, es)
	}
	os.WriteFile(out, nil, 0o644) // you fixed the config map
	tick(t, l, flow.WatchTickIn{Name: "crashloops", Kind: "tick"})
	var cleared bool
	pool.QueryRow(ctx, `select gone_at is not null from town.threads where id = $1`, threadID).Scan(&cleared)
	if !cleared {
		t.Fatal("the signal did not clear")
	}
	if err := post(ctx, l.session, "/v1/threads/"+threadID+"/seen", map[string]string{}, nil); err != nil {
		t.Fatal(err)
	}
	var seen bool
	pool.QueryRow(ctx, `select seen_at is not null from town.threads where id = $1`, threadID).Scan(&seen)
	if !seen {
		t.Fatal("the thread is not seen after pw thread seen")
	}
}

// TestAskStepCrash (a crash after each step type): a plan's ask step is answered, the agent
// step after it runs with the reply, and the core dies before the judge; after recovery the question
// is not asked again, no step runs twice, and the judge answers.
func TestAskStepCrash(t *testing.T) {
	l := startLiveTown(t)
	ctx := context.Background()
	fs := startFakeSteps(t, l, func(in flow.StepIn, n int) flow.StepOut {
		switch {
		case in.Kind == "mayor" && promptKind(in.Prompt) == ":plan":
			return flow.StepOut{Outcome: "result", Result: json.RawMessage(`{"plan": {"goal": "why is checkout slow", "steps": [
				{"id": "Q", "do": "ask", "question": "Which namespace runs checkout?"},
				{"id": "W", "do": "agent", "after": ["Q"], "prompt": "look at checkout in the namespace Q names"}]}}`)}
		case in.Kind == "mayor":
			return result(map[string]any{"verdict": "answer", "answer": "checkout waits on the db", "evidence": []map[string]string{{"node": "system/shop", "note": "n"}}})
		case !strings.Contains(in.Prompt, "shop-eu"):
			return flow.StepOut{Outcome: "failed", Reason: "W's prompt lacks the reply to Q"}
		}
		return finding("checkout waits on the db", 0.9)
	})
	reached := make(chan struct{})
	l.srv.Core.Hook = func(p string) {
		if p == "judge:1" {
			close(reached)
			select {} // the core dies here
		}
	}
	threadID, id := askThread(t, l, "why is checkout slow")
	replyRow(t, l, waitRow(t, l, threadID, "question").ID, "shop-eu")
	select {
	case <-reached:
	case <-time.After(90 * time.Second):
		rs, _ := l.srv.Pool.Query(ctx, `select id, state, coalesce(fail_reason, '') from town.tasks union all
			select id, kind || ' ' || state, coalesce(reply, '') from town.inbox where thread_id = $1`, threadID)
		for rs.Next() {
			var a, b, c string
			rs.Scan(&a, &b, &c)
			t.Log(a, b, c)
		}
		rs.Close()
		t.Fatal("never reached the judge turn")
	}
	l.stop()

	cctx, cancel := context.WithCancel(ctx)
	defer cancel()
	s2, stop2, err := StartCore(cctx, CoreConfig{Dir: l.dir, DatabaseURL: l.dbURL, Version: "test", Log: slog.New(slog.DiscardHandler), Register: registerTest})
	if err != nil {
		t.Fatal(err)
	}
	defer stop2()
	if o := awaitInvestigation(t, s2.Core.F.Ctx, id); o.Outcome != "answered" {
		t.Fatalf("outcome %+v", o)
	}
	if tw := fs.twice(); len(tw) > 0 {
		t.Fatalf("steps ran twice: %v", tw)
	}
	var questions int
	s2.Pool.QueryRow(ctx, `select count(*) from town.inbox where thread_id = $1 and message like 'reply:%'`, threadID).Scan(&questions)
	if questions != 1 {
		t.Fatalf("%d question rows, want 1 (not asked again after the crash)", questions)
	}
}
