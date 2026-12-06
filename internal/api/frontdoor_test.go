package api

import (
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
// case reinvestigate, an alert, a job's schedule and a probe's findings each start an
// investigation, and every work workflow is an intake's child. A job waits for the overseer's
// approval like a watch, and its schedule starts intake; a watch's starts its probe.
func TestFrontDoor(t *testing.T) {
	l := startLiveTown(t)
	ctx := context.Background()
	startFakeSteps(t, l, func(in flow.StepIn, n int) flow.StepOut {
		switch {
		case in.Role == "mayor" && promptKind(in.Prompt) == ":plan":
			return result(map[string]any{"plan": map[string]any{"goal": "g", "steps": []map[string]any{{"id": "A", "do": "agent", "prompt": "look"}}}})
		case in.Role == "mayor":
			return result(map[string]any{"verdict": "answer", "answer": "found it", "evidence": []map[string]string{{"node": "system/shop", "note": "n"}}})
		}
		return finding("seen", 0.9)
	})
	d := l.srv.Core.F.Ctx
	var invs []string

	var asked Case // pw ask
	if err := post(ctx, l.session, "/v1/cases", map[string]any{"title": "why is shop slow", "ask": "why is shop slow"}, &asked); err != nil || asked.Investigation == nil {
		t.Fatalf("ask: %v %+v", err, asked)
	}
	invs = append(invs, *asked.Investigation)

	_, inv := openCase(t, l, "shop/front") // pw case reinvestigate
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
	if err != nil || l.srv.Pool.QueryRow(ctx, `select id, route from town.investigations where case_id = $1`, flow.JobCase("budget")).Scan(&inv, &route) != nil || route != plan.RouteResponder {
		t.Fatalf("job tick: %v, route %q", err, route)
	}
	invs = append(invs, inv)

	// a probe's findings: the watch's schedule starts its probe, which hands intake the output
	out := filepath.Join(t.TempDir(), "out")
	os.WriteFile(out, []byte(`{"key": "shop/zebra", "summary": "zebra crash loops"}`+"\n"), 0o644)
	addWatch(t, l, "zoo", 1, "active", fmt.Sprintf("#!/bin/sh\n# pw-watch: zoo\n# every: 1m\n# respond: \"Find why.\"\ncat %s\n", out))
	if err := l.srv.Core.SyncSchedules(ctx); err != nil {
		t.Fatal(err)
	}
	tick, err := dbos.TriggerSchedule[string](d, flow.ScheduleName("zoo"))
	if err == nil {
		_, err = tick.GetResult(dbos.WithHandleTimeout(90 * time.Second))
	}
	if err != nil || l.srv.Pool.QueryRow(ctx, `select i.id from town.investigations i join town.cases c on c.id = i.case_id where c.key = 'shop/zebra'`).Scan(&inv) != nil {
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
// core comes up and the look fires once, after its wait, through intake onto the same Case: a new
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
		case in.Role == "mayor" && promptKind(in.Prompt) == ":plan":
			for _, line := range strings.Split(in.Prompt, "\n") {
				if strings.HasPrefix(line, "Connections (uses") {
					mu.Lock()
					offers = append(offers, line)
					mu.Unlock()
				}
			}
			return result(map[string]any{"plan": map[string]any{"goal": "g", "steps": []map[string]any{{"id": "A", "do": "agent", "prompt": "look", "uses": []string{"kube"}}}}})
		case in.Role == "mayor" && judged.Add(1) == 1:
			return result(map[string]any{"verdict": "later", "after": "3s", "why": "the rollout is still going"})
		case in.Role == "mayor":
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
	caseID, first := openCase(t, l, "shop/later")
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
		s2.Pool.QueryRow(ctx, `select id from town.investigations where case_id = $1 and id <> $2`, caseID, first).Scan(&second)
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
		(select count(*) from town.investigations where case_id = $3), (select rounds from town.investigations where id = $1)
		from town.investigations i where i.id = $2`, first, second, caseID).Scan(&reason, &follows, &by, &uses, &n, &rounds)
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
