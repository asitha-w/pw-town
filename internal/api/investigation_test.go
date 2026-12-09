package api

import (
	"context"
	"encoding/json"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/dbos-inc/dbos-transact-golang/dbos"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/asitha-w/pw-town/internal/api/client"
	"github.com/asitha-w/pw-town/internal/flow"
	"github.com/asitha-w/pw-town/internal/inbox"
	"github.com/asitha-w/pw-town/internal/town"
)

// fakeSteps is a runner process serving agents and agents:staff whose agent workflow answers from
// a script instead of running claude. It counts runs per task id.
type fakeSteps struct {
	mu     sync.Mutex
	runs   map[string]int
	script func(in flow.StepIn, n int) flow.StepOut // n: how many steps of this role ran before
	kinds  map[string]int
	f      *flow.Flow // its DBOS process: another process of the app, for sends while the core is down
}

func startFakeSteps(t *testing.T, l *liveTown, script func(in flow.StepIn, n int) flow.StepOut) *fakeSteps {
	t.Helper()
	return startFakeStepsAs(t, l, "fake-steps", script)
}

// startFakeStepsAs is startFakeSteps as the DBOS executor id: several serve the agents queues in
// parallel (each takes one step at a time).
func startFakeStepsAs(t *testing.T, l *liveTown, executor string, script func(in flow.StepIn, n int) flow.StepOut) *fakeSteps {
	t.Helper()
	fs := &fakeSteps{runs: map[string]int{}, kinds: map[string]int{}, script: script}
	cfg, err := town.Load(l.dir)
	if err != nil {
		t.Fatal(err)
	}
	step := func(ctx dbos.Context, in flow.StepIn) (flow.StepOut, error) {
		fs.mu.Lock()
		fs.runs[in.Task]++
		n := fs.kinds[in.Kind+promptKind(in.Prompt)]
		fs.kinds[in.Kind+promptKind(in.Prompt)]++
		fs.mu.Unlock()
		return fs.script(in, n), nil
	}
	f, err := flow.Launch(context.Background(), flow.Options{ExecutorID: executor, DatabaseURL: l.dbURL,
		Listen: slices.DeleteFunc(flow.QueuesOf(cfg), func(q string) bool { return !strings.HasPrefix(q, "agents") }), Town: cfg, Logger: slog.New(slog.DiscardHandler),
		Register: func(d dbos.Context) { dbos.RegisterWorkflow(d, step, dbos.WithWorkflowName(flow.WfAgent)) }})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(f.Shutdown)
	fs.f = f
	return fs
}

// pool is a database pool beside the fake steps' process.
func (fs *fakeSteps) pool(t *testing.T, l *liveTown) *pgxpool.Pool {
	p, err := pgxpool.New(context.Background(), l.dbURL)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(p.Close)
	return p
}

func promptKind(p string) string {
	switch {
	case strings.HasPrefix(p, "Write the plan"):
		return ":plan"
	case strings.HasPrefix(p, "Judge"):
		return ":judge"
	}
	return ""
}

// twice reports the task ids that ran more than once.
func (fs *fakeSteps) twice() []string {
	fs.mu.Lock()
	defer fs.mu.Unlock()
	var out []string
	for id, n := range fs.runs {
		if n > 1 {
			out = append(out, id)
		}
	}
	return out
}

func post(ctx context.Context, c *client.Client, path string, in, out any) error {
	_, err := c.Do(ctx, "POST", path, in, out)
	return err
}

func result(v any) flow.StepOut {
	b, _ := json.Marshal(v)
	return flow.StepOut{Outcome: "result", Result: b}
}

func finding(text string, conf float64) flow.StepOut {
	return result(map[string]any{"finding": text, "evidence": []map[string]string{{"node": "system/shop", "note": "n"}}, "confidence": conf})
}

// openThread makes a Thread from the overseer and starts an investigation on it through the API.
func openThread(t *testing.T, l *liveTown, key string) (threadID, inv string) {
	t.Helper()
	ctx := context.Background()
	threadID = "th-" + strings.ReplaceAll(key, "/", "")
	if _, err := l.srv.Pool.Exec(ctx, `insert into town.threads (id, key, title, source) values ($1, $2, 'why is shop slow', 'overseer')`, threadID, key); err != nil {
		t.Fatal(err)
	}
	var out map[string]string
	if err := post(ctx, l.session, "/v1/threads/"+threadID+"/reinvestigate", map[string]string{}, &out); err != nil {
		t.Fatal(err)
	}
	return threadID, out["investigation"]
}

// waitRow waits for the one open inbox row of a kind, or of what a direction waits for (plan,
// question, runner), on a Thread.
func waitRow(t *testing.T, l *liveTown, threadID, kind string) inbox.Row {
	t.Helper()
	for deadline := time.Now().Add(60 * time.Second); time.Now().Before(deadline); time.Sleep(100 * time.Millisecond) {
		var id string
		var n int
		l.srv.Pool.QueryRow(context.Background(), `select count(*), coalesce(min(id), '') from town.inbox where thread_id = $1
			and (kind = $2 or `+inbox.WhatSQL+` = $2) and state = 'open'`,
			threadID, kind).Scan(&n, &id)
		if n > 1 {
			t.Fatalf("%d open %s rows on %s, want 1", n, kind, threadID)
		}
		if n == 1 {
			row, _ := inbox.Get(context.Background(), inbox.Pgx(l.srv.Pool), id)
			return row
		}
	}
	t.Fatalf("no open %s row on %s", kind, threadID)
	return inbox.Row{}
}

func replyRow(t *testing.T, l *liveTown, id, text string) {
	t.Helper()
	if err := post(context.Background(), l.session, "/v1/inbox/"+id+"/reply", map[string]string{"text": text}, nil); err != nil {
		t.Fatal(err)
	}
}

func awaitInvestigation(t *testing.T, ctx dbos.Context, id string) flow.InvestigationOut {
	t.Helper()
	h, err := dbos.RetrieveWorkflow[flow.InvestigationOut](ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	out, err := h.GetResult(dbos.WithHandleTimeout(120 * time.Second))
	if err != nil {
		t.Fatalf("investigation %s: %v", id, err)
	}
	return out
}

const firstPlan = `{"plan": {"goal": "why is shop slow", "steps": [
  {"id": "A", "do": "agent", "uses": ["kube"], "prompt": "look at the pods"},
  {"id": "B", "do": "agent", "uses": ["kube"], "prompt": "list the pods"},
  {"id": "C", "do": "agent", "after": ["A"], "prompt": "check the config A found", "skip": "results.A.confidence < 0.5"},
  {"id": "E", "do": "agent", "after": ["B"], "prompt": "never runs", "skip": "status.B == 'done'"}]}}`

// TestInvestigation: the Mayor plans; round 1 runs A (failed once, retried) and B together, then C after A, and skips E; the judge adds D, which waits on
// you (autonomy extension); the core dies before the second judge turn and, after recovery, nothing
// that finished runs again; the second judge answers and the Thread is answered.
func TestInvestigation(t *testing.T) {
	l := startLiveTown(t)
	ctx := context.Background()
	fs := startFakeSteps(t, l, func(in flow.StepIn, n int) flow.StepOut {
		switch {
		case in.Kind == "mayor" && promptKind(in.Prompt) == ":plan":
			return flow.StepOut{Outcome: "result", Result: json.RawMessage(firstPlan)}
		case in.Kind == "mayor" && n == 0:
			if !strings.Contains(in.Prompt, "- E: skipped") {
				return flow.StepOut{Outcome: "failed", Reason: "judge did not see E skipped: " + in.Prompt}
			}
			return result(map[string]any{"verdict": "more", "why": "need the events", "steps": []map[string]any{{"id": "D", "do": "agent", "prompt": "events", "after": []string{"C"}}}})
		case in.Kind == "mayor":
			return result(map[string]any{"verdict": "answer", "answer": "Decide whether to fix the config map typo", "action": "direction",
				"evidence": []map[string]string{{"node": "system/shop", "note": "n"}}})
		case strings.HasSuffix(in.Task, ".A.1"):
			return flow.StepOut{Outcome: "failed", Reason: "no-result"}
		case strings.Contains(in.Task, ".C."):
			if !strings.Contains(in.Prompt, "pods are fine") {
				return flow.StepOut{Outcome: "failed", Reason: "C's prompt lacks A's result"}
			}
		}
		return finding("pods are fine", 0.9)
	})
	reached := make(chan struct{})
	l.srv.Core.Hook = func(p string) {
		if p == "judge:2" {
			close(reached)
			select {} // the core dies here
		}
	}
	threadID, id := openThread(t, l, "shop/slow")
	if err := post(ctx, l.session, "/v1/threads/"+threadID+"/reinvestigate", map[string]string{}, nil); err == nil || status(t, err) != 409 {
		t.Fatalf("a second running investigation: %v", err)
	}
	row := waitRow(t, l, threadID, "plan")
	if !strings.Contains(row.Body, "id: D") {
		t.Fatalf("plan row body: %s", row.Body)
	}
	replyRow(t, l, row.ID, "ok")
	select {
	case <-reached:
	case <-time.After(90 * time.Second):
		t.Fatal("never reached the second judge turn")
	}
	l.stop()

	cctx, cancel := context.WithCancel(ctx)
	defer cancel()
	s2, stop2, err := StartCore(cctx, CoreConfig{Dir: l.dir, DatabaseURL: l.dbURL, Version: "test", Log: slog.New(slog.DiscardHandler), Register: registerTest})
	if err != nil {
		t.Fatal(err)
	}
	defer stop2()
	if out := awaitInvestigation(t, s2.Core.F.Ctx, id); out.Outcome != "answered" {
		t.Fatalf("outcome %+v", out)
	}
	if tw := fs.twice(); len(tw) > 0 {
		t.Fatalf("steps ran twice: %v", tw)
	}
	var state, answer string
	var rounds, plans, tasks int
	s2.Pool.QueryRow(ctx, `select t.work, coalesce(t.answer,''), i.rounds, (select count(*) from town.plans where investigation = i.id),
		(select count(*) from town.tasks where investigation = i.id)
		from town.threads t join town.investigations i on i.thread_id = t.id where i.id = $1`, id).Scan(&state, &answer, &rounds, &plans, &tasks)
	// tasks: the plan turn, A twice, B, C, D, two judge turns (E was skipped)
	if state != "idle" || answer != "Decide whether to fix the config map typo" || rounds != 2 || plans != 2 || tasks != 8 {
		t.Fatalf("thread %s %q, rounds %d, plans %d, tasks %d", state, answer, rounds, plans, tasks)
	}
	var open int
	var title string
	s2.Pool.QueryRow(ctx, `select count(*), min(title) from town.inbox where thread_id = $1 and kind = 'direction' and state = 'open'`, threadID).Scan(&open, &title)
	if open != 1 || title != "Direction: investigation "+id+" needs your decision" {
		t.Fatalf("%d open direction rows: %q", open, title)
	}
}

// TestInvestigationNoPlan: a Mayor that cannot plan leaves exactly one open plan row, also across a
// core restart; the plan you submit runs; a done rule answers without a judge turn.
func TestInvestigationNoPlan(t *testing.T) {
	l := startLiveTown(t)
	ctx := context.Background()
	fs := startFakeSteps(t, l, func(in flow.StepIn, n int) flow.StepOut {
		if in.Kind == "mayor" {
			return flow.StepOut{Outcome: "failed", Reason: "claude-limited"}
		}
		return finding("disk is full", 0.95)
	})
	threadID, id := openThread(t, l, "shop/disk")
	waitRow(t, l, threadID, "plan")
	var attempts int
	l.srv.Pool.QueryRow(ctx, `select recovery_attempts from dbos.workflow_status where workflow_uuid = $1`, id).Scan(&attempts)
	l.stop()
	cctx, cancel := context.WithCancel(ctx)
	defer cancel()
	s2, stop2, err := StartCore(cctx, CoreConfig{Dir: l.dir, DatabaseURL: l.dbURL, Version: "test", Log: slog.New(slog.DiscardHandler), Register: registerTest})
	if err != nil {
		t.Fatal(err)
	}
	defer stop2()
	for deadline := time.Now().Add(30 * time.Second); ; time.Sleep(50 * time.Millisecond) { // recovery replays the wait
		var now int
		s2.Pool.QueryRow(ctx, `select recovery_attempts from dbos.workflow_status where workflow_uuid = $1`, id).Scan(&now)
		if now > attempts {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("investigation %s was not recovered (attempts %d)", id, now)
		}
	}
	l.srv = s2
	row := waitRow(t, l, threadID, "plan")
	if _, _, err := s2.closeRow(ctx, row.ID, "goal: g\nsteps:\n  - {id: A, do: agent, prompt: look}\ndone: 'results.A.confidence > 0.9'", "session",
		func(inbox.Row) error { return nil }); err != nil {
		t.Fatal(err)
	}
	if out := awaitInvestigation(t, s2.Core.F.Ctx, id); out.Outcome != "answered" {
		t.Fatalf("outcome %+v", out)
	}
	var by, answer string
	s2.Pool.QueryRow(ctx, `select answered_by, answer from town.investigations where id = $1`, id).Scan(&by, &answer)
	if by != "rule" || answer != "A: disk is full" {
		t.Fatalf("answered by %q: %q", by, answer)
	}
	fs.mu.Lock()
	defer fs.mu.Unlock()
	if fs.kinds["mayor:plan"] != 2 || fs.kinds["mayor:judge"] != 0 {
		t.Fatalf("mayor turns: %v (want 2 plan attempts, no judge)", fs.kinds)
	}
}

// TestInvestigationOutOfRounds: autonomous, one round; a judge whose steps are refused uses the
// round; you are asked, reply stop, and the investigation ends unanswered with the Thread open.
// A step that needs a runner that is not up waits on you until its heartbeat.
func TestInvestigationOutOfRounds(t *testing.T) {
	l := startLiveTown(t, func(c *town.Config) {
		c.Autonomy, c.Limits.MaxRounds = "autonomous", 1
		c.Runners = append(c.Runners, town.Runner{Name: "remote", Where: "docker", Serves: []string{"agents:deep"}})
	})
	ctx := context.Background()
	startFakeSteps(t, l, func(in flow.StepIn, n int) flow.StepOut {
		switch promptKind(in.Prompt) {
		case ":plan":
			return result(map[string]any{"plan": map[string]any{"goal": "g", "steps": []map[string]any{{"id": "A", "do": "agent", "queue": "agents:deep", "prompt": "logs"}}}})
		case ":judge":
			return result(map[string]any{"verdict": "more", "why": "w", "steps": []map[string]any{{"id": "A", "do": "ask", "question": "again?"}}})
		}
		return finding("logs say 302", 0.5)
	})
	threadID, id := openThread(t, l, "shop/rounds")
	row := waitRow(t, l, threadID, "runner")
	if !strings.Contains(row.Body, "Needs: agents:deep") {
		t.Fatalf("runner row: %s", row.Body)
	}
	rtok, _ := town.ReadSecret(l.dir, town.TokenFile("runner"))
	rc := client.New(l.session.URL, rtok)
	if err := post(ctx, rc, "/v1/runners/heartbeat", map[string]any{"id": "remote-1", "name": "remote", "where": "docker",
		"serves": []string{"agents:deep"}, "connections": []string{}, "version": "test", "started_at": time.Now()}, nil); err != nil {
		t.Fatal(err)
	}
	row = waitRow(t, l, threadID, "question")
	if !strings.Contains(row.Body, "judge rounds") {
		t.Fatalf("question: %s", row.Body)
	}
	replyRow(t, l, row.ID, "stop")
	if out := awaitInvestigation(t, l.srv.Core.F.Ctx, id); out.Outcome != "asked" || out.Reason != "out-of-rounds" {
		t.Fatalf("outcome %+v", out)
	}
	if st := threadWork(t, l.srv, threadID); st != "idle" {
		t.Fatalf("thread state %s", st)
	}
}
