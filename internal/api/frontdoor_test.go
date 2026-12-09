package api

import (
	"cmp"
	"context"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/dbos-inc/dbos-transact-golang/dbos"
	"github.com/jackc/pgx/v5"

	"github.com/asitha-w/pw-town/internal/flow"
	"github.com/asitha-w/pw-town/internal/plan"
)

// workParents fails unless every work workflow DBOS knows was started by an intake workflow.
func workParents(t *testing.T, d dbos.Context, want int) {
	t.Helper()
	ws, err := dbos.ListWorkflows(d, dbos.WithFilterName(flow.WfWork), dbos.WithFilterLoadInput(false), dbos.WithFilterLoadOutput(false))
	if err != nil || len(ws) != want {
		t.Fatalf("work workflows: %d %v; want %d", len(ws), err, want)
	}
	for _, w := range ws {
		ps, err := dbos.ListWorkflows(d, dbos.WithFilterWorkflowIDs(w.ParentWorkflowID), dbos.WithFilterLoadInput(false), dbos.WithFilterLoadOutput(false))
		if err != nil || len(ps) != 1 || ps[0].Name != flow.WfIntake {
			t.Fatalf("work %s was started by %q (%v), not by intake", w.ID, w.ParentWorkflowID, ps)
		}
	}
}

// TestFrontDoor: every kind of signal reaches work through intake and no other way. pw ask, pw
// thread reinvestigate, an alert, a job's schedule and a probe's findings each start an
// investigation, and every work workflow is an intake's child. A job waits for the overseer's
// approval like a watch, and its schedule starts intake; a watch's starts its probe.
func TestFrontDoor(t *testing.T) {
	l := startLiveTown(t)
	ctx := context.Background()
	startFakeSteps(t, l, func(in flow.StepIn, n int) flow.StepOut {
		switch {
		case in.Kind == "mayor" && promptKind(in.Prompt) == ":plan":
			return result(map[string]any{"plan": map[string]any{"goal": "g", "steps": []map[string]any{{"id": "A", "do": "agent", "prompt": "look"}}}})
		case in.Kind == "mayor":
			return result(map[string]any{"verdict": "answer", "answer": "found it", "evidence": []map[string]string{{"node": "system/shop", "note": "n"}}})
		}
		return finding("seen", 0.9)
	})
	d := l.srv.Core.F.Ctx
	var invs []string

	var asked Thread // pw ask
	if err := post(ctx, l.session, "/v1/threads", map[string]any{"title": "why is shop slow", "ask": "why is shop slow"}, &asked); err != nil || asked.Investigation == nil {
		t.Fatalf("ask: %v %+v", err, asked)
	}
	invs = append(invs, *asked.Investigation)

	_, inv := openThread(t, l, "shop/front") // pw thread reinvestigate
	invs = append(invs, inv)

	var sent string // an alert
	if err := pgx.BeginFunc(ctx, l.srv.Pool, func(tx pgx.Tx) (err error) {
		sent, err = l.srv.Core.Send(tx, flow.Signal{Kind: flow.SigAlert, Key: "alert/shop-5xx", Title: "shop answers 5xx", By: "alert"})
		return err
	}); err != nil {
		t.Fatal(err)
	}
	inv, err := l.srv.Core.Await(sent)
	if err != nil {
		t.Fatalf("alert: %v", err)
	}
	invs = append(invs, inv)

	// a job: proposed, waits for approval, then its schedule fires
	var def Def
	if err := post(ctx, l.session, "/v1/defs", map[string]string{"kind": "job",
		"body": "# pw-job: budget\n# every: 6h\n# role: investigator\nCheck the shop's error budget.\n"}, &def); err != nil || def.State != "proposed" {
		t.Fatalf("propose job: %v %+v", err, def)
	}
	var asks int
	l.srv.Pool.QueryRow(ctx, `select count(*) from town.inbox where kind = 'approval' and state = 'open' and subject = 'def:job/budget@1'`).Scan(&asks)
	if _, err := dbos.TriggerSchedule[any](d, flow.JobSchedule("budget")); err == nil || asks != 1 {
		t.Fatalf("a proposed job has a schedule (%v) or no approval asked (%d)", err, asks)
	}
	if err := post(ctx, l.session, "/v1/defs/job/budget/activate", map[string]int{"version": 1}, nil); err != nil {
		t.Fatal(err)
	}
	h, err := dbos.TriggerSchedule[any](d, flow.JobSchedule("budget"))
	if err == nil {
		_, err = h.GetResult(dbos.WithHandleTimeout(90 * time.Second))
	}
	var route string
	if err != nil || l.srv.Pool.QueryRow(ctx, `select id, route from town.investigations where thread_id = $1`, flow.JobThread("budget")).Scan(&inv, &route) != nil || route != plan.RouteResponder {
		t.Fatalf("job tick: %v, route %q", err, route)
	}
	var target, job string
	l.srv.Pool.QueryRow(ctx, `select labels->>'target', labels->>'job' from town.telemetry where run = $1 and name = $2`,
		h.GetWorkflowID(), flow.UnitFire).Scan(&target, &job)
	if target != flow.SigJob || job != "budget" {
		t.Fatalf("the job's fire record: target %q, job %q", target, job)
	}
	invs = append(invs, inv)

	// a probe's findings: the watch's schedule starts its probe, which hands intake the output
	out := filepath.Join(t.TempDir(), "out")
	os.WriteFile(out, []byte(`{"key": "shop/zebra", "summary": "zebra crash loops"}`+"\n"), 0o644)
	addWatch(t, l, "zoo", 1, "active", fmt.Sprintf("#!/bin/sh\n# pw-watch: zoo\n# every: 1m\n# respond: \"Find why.\"\ncat %s\n", out))
	if err := l.srv.Core.SyncSchedules(ctx); err != nil {
		t.Fatal(err)
	}
	tick, err := dbos.TriggerSchedule[string](d, flow.WatchSchedule("zoo"))
	if err == nil {
		_, err = tick.GetResult(dbos.WithHandleTimeout(90 * time.Second))
	}
	if err != nil || l.srv.Pool.QueryRow(ctx, `select i.id from town.investigations i join town.threads c on c.id = i.thread_id where c.key = 'shop/zebra'`).Scan(&inv) != nil {
		t.Fatalf("watch tick: %v", err)
	}
	if ps, _ := dbos.ListWorkflows(d, dbos.WithFilterWorkflowIDs(tick.GetWorkflowID()+".probe")); len(ps) != 1 || ps[0].Name != flow.WfProbe {
		t.Fatalf("the tick started no probe: %v", ps)
	}
	invs = append(invs, inv)

	for _, id := range invs {
		if o := awaitInvestigation(t, d, id); o.Outcome != "answered" {
			t.Fatalf("%s: %+v", id, o)
		}
	}
	workParents(t, d, len(invs))
}

// TestLaterLook: the Mayor's judge asks for a later look and the core dies right after. A new
// core comes up and the look fires once, after its wait, through intake onto the same Thread: a new
// investigation that follows the first, whose plans see only the connections the first's steps
// used, and which counts the first's rounds.
func TestLaterLook(t *testing.T) {
	old := plan.LaterMin
	plan.LaterMin = time.Second
	t.Cleanup(func() { plan.LaterMin = old })
	l := startLiveTown(t)
	ctx := context.Background()
	var judged atomic.Int32
	var mu sync.Mutex
	var offers []string // the connections line of each plan prompt
	startFakeSteps(t, l, func(in flow.StepIn, n int) flow.StepOut {
		switch {
		case in.Kind == "mayor" && promptKind(in.Prompt) == ":plan":
			for _, line := range strings.Split(in.Prompt, "\n") {
				if strings.HasPrefix(line, "Connections (uses") {
					mu.Lock()
					offers = append(offers, line)
					mu.Unlock()
				}
			}
			return result(map[string]any{"plan": map[string]any{"goal": "g", "steps": []map[string]any{{"id": "A", "do": "agent", "prompt": "look", "uses": []string{"kube"}}}}})
		case in.Kind == "mayor" && judged.Add(1) == 1:
			return result(map[string]any{"verdict": "later", "after": "3s", "why": "the rollout is still going"})
		case in.Kind == "mayor":
			return result(map[string]any{"verdict": "answer", "answer": "rolled out", "evidence": []map[string]string{{"node": "system/shop", "note": "n"}}})
		}
		return finding("seen", 0.9)
	})
	reached := make(chan struct{})
	l.srv.Core.Hook = func(p string) {
		if p == "later" {
			close(reached)
			select {} // the core dies here, the look asked for
		}
	}
	threadID, first := openThread(t, l, "shop/later")
	select {
	case <-reached:
	case <-time.After(90 * time.Second):
		t.Fatal("the judge never asked for a later look")
	}
	l.stop()
	cctx, cancel := context.WithCancel(ctx)
	defer cancel()
	s2, stop2, err := StartCore(cctx, CoreConfig{Dir: l.dir, DatabaseURL: l.dbURL, Version: "test", Log: slog.New(slog.DiscardHandler), Register: registerTest})
	if err != nil {
		t.Fatal(err)
	}
	defer stop2()
	var second string
	for deadline := time.Now().Add(90 * time.Second); second == "" && time.Now().Before(deadline); time.Sleep(200 * time.Millisecond) {
		s2.Pool.QueryRow(ctx, `select id from town.investigations where thread_id = $1 and id <> $2`, threadID, first).Scan(&second)
	}
	if second == "" {
		t.Fatal("the later look never started")
	}
	if o := awaitInvestigation(t, s2.Core.F.Ctx, second); o.Outcome != "answered" {
		t.Fatalf("the later look: %+v", o)
	}
	var reason, follows, by string
	var uses []string
	var n, rounds int
	s2.Pool.QueryRow(ctx, `select (select stop_reason from town.investigations where id = $1), i.follows, i.started_by, i.uses,
		(select count(*) from town.investigations where thread_id = $3), (select rounds from town.investigations where id = $1)
		from town.investigations i where i.id = $2`, first, second, threadID).Scan(&reason, &follows, &by, &uses, &n, &rounds)
	if reason != "later" || follows != first || by != "mayor" || fmt.Sprint(uses) != "[kube]" || n != 2 || rounds != 1 {
		t.Fatalf("first ended %q; the look follows %q, by %q, uses %v; %d investigations; first used %d rounds", reason, follows, by, uses, n, rounds)
	}
	looks, err := dbos.ListWorkflows(s2.Core.F.Ctx, dbos.WithFilterName(flow.WfIntake), dbos.WithFilterParentWorkflowID(first))
	if err != nil || len(looks) != 1 || looks[0].ID != first+".later" || looks[0].Status != dbos.WorkflowStatusSuccess {
		t.Fatalf("the look's intake: %v %v", looks, err)
	}
	workParents(t, s2.Core.F.Ctx, 2)
	mu.Lock()
	defer mu.Unlock()
	if len(offers) != 2 || !strings.Contains(offers[0], "gh") || strings.Contains(offers[1], "gh") || !strings.Contains(offers[1], "kube") {
		t.Fatalf("connections offered to the plans: %q", offers)
	}
}

// TestSignalQueued: when intake has not run within flow.AwaitIntake (a busy core queue), the
// committed signal is not an error: pw ask returns its Thread with no investigation yet and says
// it is queued, pw thread reinvestigate answers 202 queued; both investigations start once intake
// runs.
func TestSignalQueued(t *testing.T) {
	old := flow.AwaitIntake
	flow.AwaitIntake = time.Second
	t.Cleanup(func() { flow.AwaitIntake = old })
	l := startLiveTown(t)
	ctx := context.Background()
	startFakeSteps(t, l, func(in flow.StepIn, n int) flow.StepOut {
		switch {
		case in.Kind == "mayor" && promptKind(in.Prompt) == ":plan":
			return result(map[string]any{"plan": map[string]any{"goal": "g", "steps": []map[string]any{{"id": "A", "do": "agent", "prompt": "look"}}}})
		case in.Kind == "mayor":
			return result(map[string]any{"verdict": "answer", "answer": "found it", "evidence": []map[string]string{{"node": "system/shop", "note": "n"}}})
		}
		return finding("seen", 0.9)
	})
	hold := make(chan struct{})
	l.srv.Core.Hook = func(p string) {
		if p == "intake" {
			<-hold // the core queue is busy
		}
	}
	var asked Thread
	if err := post(ctx, l.session, "/v1/threads", map[string]any{"title": "why is shop slow", "ask": "why is shop slow"}, &asked); err != nil ||
		asked.Investigation != nil || !strings.Contains(asked.Note, "queued") {
		t.Fatalf("ask on a busy queue: %v %+v", err, asked)
	}
	threadID := "th-shopqueued"
	if _, err := l.srv.Pool.Exec(ctx, `insert into town.threads (id, key, title, source) values ($1, 'shop/queued', 'why', 'overseer')`, threadID); err != nil {
		t.Fatal(err)
	}
	var out map[string]any
	code, err := l.session.Do(ctx, "POST", "/v1/threads/"+threadID+"/reinvestigate", map[string]string{}, &out)
	if err != nil || code != 202 || out["queued"] != true {
		t.Fatalf("reinvestigate on a busy queue: %d %v %v", code, out, err)
	}
	close(hold)
	for _, c := range []string{asked.ID, threadID} {
		var inv string
		for deadline := time.Now().Add(60 * time.Second); inv == "" && time.Now().Before(deadline); time.Sleep(200 * time.Millisecond) {
			l.srv.Pool.QueryRow(ctx, `select id from town.investigations where thread_id = $1`, c).Scan(&inv)
		}
		if inv == "" {
			t.Fatalf("the queued signal for %s started nothing", c)
		}
		if o := awaitInvestigation(t, l.srv.Core.F.Ctx, inv); o.Outcome != "answered" {
			t.Fatalf("%s: %+v", inv, o)
		}
	}
}

// TestLaterLookRefusesOtherConnections: a later look's plan check reads the town as the look sees
// it: a plan naming a connection the first investigation's steps did not use is refused with the
// refusal a plan naming an unknown connection gets, and the overseer is asked for a plan.
func TestLaterLookRefusesOtherConnections(t *testing.T) {
	old := plan.LaterMin
	plan.LaterMin = time.Second
	t.Cleanup(func() { plan.LaterMin = old })
	l := startLiveTown(t)
	ctx := context.Background()
	var plans, judged atomic.Int32
	startFakeSteps(t, l, func(in flow.StepIn, n int) flow.StepOut {
		switch {
		case in.Kind == "mayor" && promptKind(in.Prompt) == ":plan":
			uses := map[int32]string{1: "kube"}[plans.Add(1)]
			uses = cmp.Or(uses, "gh") // the look's plan reaches for a connection the first never used
			return result(map[string]any{"plan": map[string]any{"goal": "g", "steps": []map[string]any{{"id": "A", "do": "agent", "prompt": "look", "uses": []string{uses}}}}})
		case in.Kind == "mayor" && judged.Add(1) == 1:
			return result(map[string]any{"verdict": "later", "after": "2s", "why": "the rollout is still going"})
		case in.Kind == "mayor":
			return result(map[string]any{"verdict": "answer", "answer": "rolled out", "evidence": []map[string]string{{"node": "system/shop", "note": "n"}}})
		}
		return finding("seen", 0.9)
	})
	threadID, first := openThread(t, l, "shop/narrow")
	row := waitRow(t, l, threadID, "plan")
	var second string
	l.srv.Pool.QueryRow(ctx, `select id from town.investigations where thread_id = $1 and id <> $2`, threadID, first).Scan(&second)
	unknown := (&plan.Doc{Goal: "g", Steps: []plan.Step{{ID: "A", Do: plan.DoAgent, Prompt: "look", Uses: []string{"nope"}}}}).Validate(l.srv.Town)
	if second == "" || unknown == nil || !strings.Contains(row.Body, `no connection "gh"`) || !strings.Contains(unknown.Error(), `no connection "nope"`) {
		t.Fatalf("the look (%q) was not refused as an unknown connection is (%v): %s", second, unknown, row.Body)
	}
	if err := post(ctx, l.session, "/v1/investigations/"+second+"/plan", map[string]string{"text": `{"goal": "g", "steps": [{"id": "A", "do": "agent", "prompt": "look", "uses": ["kube"]}]}`}, nil); err != nil {
		t.Fatal(err)
	}
	if o := awaitInvestigation(t, l.srv.Core.F.Ctx, second); o.Outcome != "answered" {
		t.Fatalf("the look: %+v", o)
	}
}
