package api

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/dbos-inc/dbos-transact-golang/dbos"

	"github.com/asitha-w/pw-town/internal/flow"
)

// TestSpendCaps: with today's town spend at limits.town_day_usd an investigation starts no Mayor
// turn and ends spend-limit, with one advice row per limit per day; a watch's Thread past
// limits.watch_day_usd likewise.
func TestSpendCaps(t *testing.T) {
	l := startLiveTown(t)
	ctx := context.Background()
	fs := startFakeSteps(t, l, quickInvestigation)
	end := func(id string) (string, string) {
		out := awaitInvestigation(t, l.srv.Core.F.Ctx, id)
		var reason string
		l.srv.Pool.QueryRow(ctx, `select stop_reason from town.investigations where id = $1`, id).Scan(&reason)
		return out.Outcome, reason
	}
	advice := func(limit string) int {
		var n int
		l.srv.Pool.QueryRow(ctx, `select count(*) from town.inbox where kind = 'advice' and wait_key like $1 and thread_id = 'th-health'`, "spend:"+limit+":%").Scan(&n)
		return n
	}
	// the watch's cap first: $2.00 by watch w1 today, the town at $2.00 of $20
	l.srv.Pool.Exec(ctx, `insert into town.threads (id, key, title, source, watch) values ('th-w1', 'w1/x', 'x', 'watch', 'w1')`)
	l.srv.Pool.Exec(ctx, `insert into town.usage (who, ref, watch, model, cost_usd) values ('worker', 'old', 'w1', 'sonnet', 2.0)`)
	var out map[string]string
	if err := post(ctx, l.session, "/v1/threads/th-w1/reinvestigate", map[string]string{}, &out); err != nil {
		t.Fatal(err)
	}
	if o, r := end(out["investigation"]); o != "stopped" || r != "spend-limit" || advice("watch_day_usd") != 1 {
		t.Fatalf("watch cap: %s %s, %d advice rows", o, r, advice("watch_day_usd"))
	}
	// a question not from a watch still runs; then the town's cap
	_, id := askThread(t, l, "q1")
	if o, _ := end(id); o == "stopped" {
		t.Fatalf("a question under the town cap stopped")
	}
	l.srv.Pool.Exec(ctx, `insert into town.usage (who, ref, model, cost_usd) values ('worker', 'old2', 'sonnet', 18.0)`)
	fs.mu.Lock()
	before := len(fs.runs)
	fs.mu.Unlock()
	for _, q := range []string{"q2", "q3"} {
		_, id := askThread(t, l, q)
		if o, r := end(id); o != "stopped" || r != "spend-limit" {
			t.Fatalf("town cap: %s %s", o, r)
		}
	}
	fs.mu.Lock()
	after := len(fs.runs)
	fs.mu.Unlock()
	if after != before || advice("town_day_usd") != 1 {
		t.Fatalf("steps started past the cap: %d → %d; %d advice rows", before, after, advice("town_day_usd"))
	}
}

// quickInvestigation is a fake Mayor and worker: a one-step plan, a step, an answer.
func quickInvestigation(in flow.StepIn, n int) flow.StepOut {
	switch promptKind(in.Prompt) {
	case ":plan":
		return result(map[string]any{"plan": map[string]any{"goal": "g", "steps": []map[string]any{{"id": "A", "do": "agent", "prompt": "look"}}}})
	case ":judge":
		return result(map[string]any{"verdict": "answer", "answer": "a", "evidence": []map[string]string{{"node": "system/shop", "note": "n"}}})
	}
	return finding("x", 0.9)
}

// TestStop: pw stop ends a running investigation (its running step is cancelled and its token
// closed, its Thread back to open), refuses tasks' tool calls but not your session's, and while
// stopped no step starts; pw start lets a new investigation run.
func TestStop(t *testing.T) {
	l := startLiveTown(t)
	ctx := context.Background()
	release := make(chan struct{})
	t.Cleanup(func() {
		select {
		case <-release:
		default:
			close(release)
		}
	})
	fs := startFakeSteps(t, l, func(in flow.StepIn, n int) flow.StepOut {
		if in.Role == "worker" && strings.Contains(in.Task, ".A.1") && n == 0 {
			<-release // the first investigation's step runs until the test lets it go
		}
		return quickInvestigation(in, n)
	})
	threadID, id := askThread(t, l, "slow one")
	work := id + ".A.1"
	for deadline := time.Now().Add(30 * time.Second); ; time.Sleep(100 * time.Millisecond) {
		fs.mu.Lock()
		n := fs.runs[work]
		fs.mu.Unlock()
		if n == 1 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("step A never started")
		}
	}
	if err := post(ctx, l.session, "/v1/stop", map[string]bool{"all": false}, nil); err != nil {
		t.Fatal(err)
	}
	var outcome, reason, task, tstate string
	l.srv.Pool.QueryRow(ctx, `select i.outcome, i.stop_reason, (select state || ' ' || fail_reason from town.tasks where id = $2), t.work
		from town.investigations i join town.threads t on t.id = i.thread_id where i.id = $1`, id, work).Scan(&outcome, &reason, &task, &tstate)
	if outcome != "stopped" || reason != "kill-switch" || task != "failed cancelled" || tstate != "idle" {
		t.Fatalf("after stop: %s %s, task %s, thread %s", outcome, reason, task, tstate)
	}
	for _, wf := range []string{id, work} {
		for deadline := time.Now().Add(20 * time.Second); ; time.Sleep(200 * time.Millisecond) {
			h, _ := dbos.RetrieveWorkflow[flow.StepOut](l.srv.Core.F.Ctx, wf)
			s, err := h.GetStatus()
			if err == nil && s.Status == dbos.WorkflowStatusCancelled {
				break
			}
			if time.Now().After(deadline) {
				t.Fatalf("workflow %s: %v", wf, s.Status)
			}
		}
	}
	close(release)
	fs.mu.Lock()
	before := len(fs.runs)
	fs.mu.Unlock()
	_, id2 := askThread(t, l, "while stopped")
	if out := awaitInvestigation(t, l.srv.Core.F.Ctx, id2); out.Reason != "kill-switch" {
		t.Fatalf("while stopped: %+v", out)
	}
	fs.mu.Lock()
	n := len(fs.runs)
	fs.mu.Unlock()
	if n != before {
		t.Fatalf("a step started while stopped")
	}
	if err := post(ctx, l.session, "/v1/start", nil, nil); err != nil {
		t.Fatal(err)
	}
	var out map[string]string
	if err := post(ctx, l.session, "/v1/threads/"+threadID+"/reinvestigate", map[string]string{}, &out); err != nil {
		t.Fatal(err)
	}
	if o := awaitInvestigation(t, l.srv.Core.F.Ctx, out["investigation"]); o.Outcome != "answered" {
		t.Fatalf("after start: %+v", o)
	}
}
