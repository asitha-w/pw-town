package api

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/dbos-inc/dbos-transact-golang/dbos"

	"github.com/asitha-w/pw-town/internal/api/client"
	"github.com/asitha-w/pw-town/internal/flow"
	"github.com/asitha-w/pw-town/internal/town"
	"github.com/asitha-w/pw-town/internal/view"
)

// traceMatches fails unless a trace holds exactly the given workflows, each under its DBOS parent
// (one level deeper), each with every step DBOS recorded for it once, and its units in the order
// of their town.telemetry records.
func traceMatches(t *testing.T, l *liveTown, tr client.Trace, ids []string) {
	t.Helper()
	ctx, d := context.Background(), l.srv.Core.F.Ctx
	if len(tr.Rows) != len(ids) {
		t.Fatalf("trace has %d workflows, want %d: %+v", len(tr.Rows), len(ids), tr.Rows)
	}
	depth := map[string]int{}
	for i, row := range tr.Rows {
		ws, err := dbos.ListWorkflows(d, dbos.WithFilterWorkflowIDs(row.ID), dbos.WithFilterLoadInput(false), dbos.WithFilterLoadOutput(false))
		if err != nil || len(ws) != 1 || ws[0].Name != row.Name || !strings.EqualFold(string(ws[0].Status), row.Status) {
			t.Fatalf("row %s (%s %s) is not DBOS's %v", row.ID, row.Name, row.Status, ws)
		}
		if p := ws[0].ParentWorkflowID; i > 0 && depth[p]+1 != row.Depth || i == 0 && row.Depth != 0 {
			t.Fatalf("row %s at depth %d; its parent %q is at %d", row.ID, row.Depth, p, depth[p])
		}
		depth[row.ID] = row.Depth
		steps, _ := dbos.GetWorkflowSteps(d, row.ID, dbos.WithStepsLoadOutput(false))
		var n int
		var names []string
		for _, u := range row.Units {
			n += len(u.Steps)
			if u.Name != "" {
				names = append(names, u.Name)
			}
		}
		var want []string
		rows, _ := l.srv.Pool.Query(ctx, `select name from town.telemetry where run = $1 order by (measures->>'steps_from')::int`, row.ID)
		for rows.Next() {
			var x string
			rows.Scan(&x)
			want = append(want, x)
		}
		rows.Close()
		if n != len(steps) || fmt.Sprint(names) != fmt.Sprint(want) {
			t.Fatalf("row %s: %d of DBOS's %d steps, units %v; want units %v", row.ID, n, len(steps), names, want)
		}
	}
	for _, id := range ids {
		if _, ok := depth[id]; !ok {
			t.Fatalf("the trace has no %s", id)
		}
	}
}

// TestTraceFinished: a watch's finding answered by its responder. The finding's Thread shows the
// work and its agents, and above them the intake, the probe and the fire that led there.
func TestTraceFinished(t *testing.T) {
	l := startLiveTown(t)
	ctx := context.Background()
	rtok, _ := town.ReadSecret(l.dir, town.TokenFile("runner"))
	startFakeSteps(t, l, func(in flow.StepIn, n int) flow.StepOut {
		if in.Kind == "mayor" {
			return result(map[string]any{"verdict": "answer", "answer": "rescheduled", "evidence": []map[string]string{{"node": "system/shop", "note": "n"}}})
		}
		// the runner's usage, with the run's calls by tool: names that are not a tool's are dropped
		client.New(l.url, rtok).Do(ctx, "POST", "/v1/tasks/"+in.Task+"/usage", map[string]any{"model": "m", "cost_usd": 0.01,
			"tools": map[string]int{"Bash": 2, "Read": 1, "no such\ntool": 5}}, nil)
		return finding("rescheduled at noon", 0.9)
	})
	out := filepath.Join(t.TempDir(), "out")
	os.WriteFile(out, []byte(`{"key": "shop/zebra", "summary": "zebra crash loops"}`+"\n"), 0o644)
	addWatch(t, l, "zoo", 1, "active", fmt.Sprintf("#!/bin/sh\n# pw-watch: zoo\n# every: 1m\n# respond: \"Find why.\"\ncat %s\n", out))
	if err := l.srv.Core.SyncSchedules(ctx); err != nil {
		t.Fatal(err)
	}
	d := l.srv.Core.F.Ctx
	if err := dbos.PauseSchedule(d, flow.WatchSchedule("zoo")); err != nil { // only the test's triggers fire
		t.Fatal(err)
	}
	h, err := dbos.TriggerSchedule[string](d, flow.WatchSchedule("zoo"))
	if err != nil {
		t.Fatal(err)
	}
	script, err := h.GetResult(dbos.WithHandleTimeout(90 * time.Second))
	var threadID, inv string
	l.srv.Pool.QueryRow(ctx, `select c.id, i.id from town.threads c join town.investigations i on i.thread_id = c.id where c.key = 'shop/zebra'`).Scan(&threadID, &inv)
	if err != nil || inv == "" {
		t.Fatalf("tick: %v", err)
	}
	if o := awaitInvestigation(t, d, inv); o.Outcome != "answered" {
		t.Fatalf("outcome %+v", o)
	}
	agents, _ := dbos.ListWorkflows(d, dbos.WithFilterParentWorkflowID(inv), dbos.WithFilterLoadInput(false), dbos.WithFilterLoadOutput(false))
	p, err := l.srv.ThreadPage(ctx, threadID)
	if err != nil || len(agents) != 2 {
		t.Fatalf("thread page: %v; %d agents", err, len(agents))
	}
	ids := []string{h.GetWorkflowID(), h.GetWorkflowID() + ".probe", script + ".apply", inv, agents[0].ID, agents[1].ID}
	traceMatches(t, l, p.Trace, ids)
	kinds := ""
	for _, r := range p.Trace.Rows { // what each agent run was given: its recorded input
		if g := r.Given; r.Name == flow.WfAgent && (g == nil || g.Task != r.ID || g.Prompt == "" || g.Model == "" || g.Profile == "") {
			t.Fatalf("agent %s was given %+v", r.ID, g)
		} else if g != nil {
			kinds += g.Kind + " "
		}
	}
	if !strings.Contains(kinds, "mayor") || !strings.Contains(kinds, "worker") || p.Trace.Kept != 14 {
		t.Fatalf("given: %q, kept %d days", kinds, p.Trace.Kept)
	}
	var tools string
	l.srv.Pool.QueryRow(ctx, `select string_agg(key || '=' || value, ' ' order by key) from town.telemetry, jsonb_each_text(measures)
		where kind = 'unit' and name = 'agent' and labels->>'role' = 'worker' and run = $1 and key like 'tool:%'`, inv).Scan(&tools)
	if tools != "tool:Bash=2 tool:Read=1" {
		t.Fatalf("the worker's record counts tools %q", tools)
	}
	if r := p.Trace.Rows; r[0].Name != flow.WfSchedule || r[1].Name != flow.WfProbe || r[2].Name != flow.WfIntake || r[3].Name != flow.WfWork {
		t.Fatalf("the chain reads %v", r[:4])
	}
	scheduleFire(t, l, "zoo")
	if err := l.srv.Core.SyncSchedules(ctx); err != nil {
		t.Fatal(err)
	}
	scheduleFire(t, l, "zoo")

	// the watch's own Thread gains workflows every tick: past the cap, the newest show, the rest are counted
	for range 2 {
		h, err := dbos.TriggerSchedule[string](d, flow.WatchSchedule("zoo"))
		if err == nil {
			_, err = h.GetResult(dbos.WithHandleTimeout(90 * time.Second))
		}
		if err != nil {
			t.Fatal(err)
		}
	}
	defer func(n int) { maxTrace = n }(maxTrace)
	maxTrace = 2
	own := flow.WatchThread("zoo")
	all, _ := dbos.ListWorkflows(d, dbos.WithFilterAttributes(map[string]any{"thread": own}), dbos.WithFilterLoadInput(false), dbos.WithFilterLoadOutput(false))
	if p, err = l.srv.ThreadPage(ctx, own); err != nil {
		t.Fatal(err)
	}
	shown := map[string]bool{}
	for _, r := range p.Trace.Rows {
		shown[r.ID] = true
	}
	// the newest maxTrace of the Thread are shown; an ancestor shown to reach them may be older than
	// a hidden workflow (a sibling cut off by the cap), never one of the newest
	hidden := 0
	for _, h := range all {
		newer := 0
		for _, w := range all {
			if shown[w.ID] && w.CreatedAt.After(h.CreatedAt) {
				newer++
			}
		}
		if !shown[h.ID] {
			hidden++
			if newer < maxTrace {
				t.Fatalf("%s is not shown, though among the newest %d of %s", h.ID, maxTrace, own)
			}
		}
	}
	if hidden == 0 || p.Trace.Older != hidden {
		t.Fatalf("%d workflows on %s, %d not shown; the trace says %d older: %+v", len(all), own, hidden, p.Trace.Older, p.Trace.Rows)
	}
	w := httptest.NewRecorder()
	view.New(l.srv, "test").Handler().ServeHTTP(w, httptest.NewRequest("GET", "http://127.0.0.1/threads/"+own, nil))
	if b := w.Body.String(); !strings.Contains(b, fmt.Sprintf("%d older workflows of this Thread", hidden)) {
		t.Fatalf("watch thread page %d: %s", w.Code, b)
	}
}

// TestTraceRunning: a running Thread. Its work waits on a person (the plan's ask step); then a
// Thread whose judge asked for a later look shows the look pending, with the time it fires.
func TestTraceRunning(t *testing.T) {
	l := startLiveTown(t)
	ctx := context.Background()
	startFakeSteps(t, l, func(in flow.StepIn, n int) flow.StepOut {
		switch {
		case in.Kind == "mayor" && promptKind(in.Prompt) == ":plan" && strings.Contains(in.Prompt, "shop/asks"):
			return result(map[string]any{"plan": map[string]any{"goal": "g", "steps": []map[string]any{{"id": "Q", "do": "ask", "question": "which shop?"}}}})
		case in.Kind == "mayor" && promptKind(in.Prompt) == ":plan":
			return result(map[string]any{"plan": map[string]any{"goal": "g", "steps": []map[string]any{{"id": "A", "do": "agent", "prompt": "look"}}}})
		case in.Kind == "mayor":
			return result(map[string]any{"verdict": "later", "after": "1h", "why": "the rollout is still going"})
		}
		return finding("seen", 0.9)
	})
	threadID, inv := openThread(t, l, "shop/asks")
	waitRow(t, l, threadID, "question")
	p, err := l.srv.ThreadPage(ctx, threadID)
	if err != nil {
		t.Fatal(err)
	}
	intakes, _ := dbos.ListWorkflows(l.srv.Core.F.Ctx, dbos.WithFilterAttributes(map[string]any{"thread": threadID}), dbos.WithFilterName(flow.WfIntake))
	agents, _ := dbos.ListWorkflows(l.srv.Core.F.Ctx, dbos.WithFilterParentWorkflowID(inv))
	ids := []string{inv}
	for _, w := range append(intakes, agents...) {
		ids = append(ids, w.ID)
	}
	traceMatches(t, l, p.Trace, ids)
	var work client.TraceRow
	for _, r := range p.Trace.Rows {
		if r.ID == inv {
			work = r
		}
	}
	if work.Status != "pending" || work.Waiting != "a person (question)" {
		t.Fatalf("the running work: %+v", work)
	}

	threadID, first := openThread(t, l, "shop/later")
	var look client.TraceRow
	for deadline := time.Now().Add(90 * time.Second); look.ID == "" && time.Now().Before(deadline); time.Sleep(200 * time.Millisecond) {
		if p, err = l.srv.ThreadPage(ctx, threadID); err != nil {
			t.Fatal(err)
		}
		for _, r := range p.Trace.Rows {
			if r.ID == first+".later" {
				look = r
			}
		}
	}
	if look.Status != "delayed" || look.FiresAt == nil || look.FiresAt.Sub(time.Now()) < 50*time.Minute || look.Waiting != "its time" {
		t.Fatalf("the pending later look: %+v", look)
	}
	engineMatches(t, l)
}

// scheduleFire: a watch's row in the Activity tab's schedule table shows the late_ms of its newest
// fire record as a duration, and the rendered tab formats no value with a wrong verb. A fire record
// older than two days is not read, even when it is the newest row.
func scheduleFire(t *testing.T, l *liveTown, name string) {
	t.Helper()
	var late int64
	if err := l.srv.Pool.QueryRow(context.Background(), `select (measures->>'late_ms')::bigint from town.telemetry where name = $1 and labels->>'watch' = $2
		and run <> 'old' order by id desc limit 1`, flow.UnitFire, name).Scan(&late); err != nil {
		t.Fatal(err)
	}
	if _, err := l.srv.Pool.Exec(context.Background(), `insert into town.telemetry (kind, name, at, run, labels, measures) values ($1, $2,
		now() - interval '3 days', 'old', jsonb_build_object('watch', $3::text), '{"late_ms": 7}')`, flow.TelemetryUnit, flow.UnitFire, name); err != nil {
		t.Fatal(err)
	}
	lane, err := l.srv.watchLane(context.Background())
	var row client.NextRun
	for _, s := range lane.Next {
		if s.Kind == "watch" && s.Name == name {
			row = s
		}
	}
	if err != nil || row.LateMs == nil || *row.LateMs != late {
		t.Fatalf("schedule %+v (%v); want late %d ms", row, err, late)
	}
	w := httptest.NewRecorder()
	view.New(l.srv, "test").Handler().ServeHTTP(w, httptest.NewRequest("GET", "http://127.0.0.1/townhall/part/watches", nil))
	cell := regexp.MustCompile(`(?s)<td>` + regexp.QuoteMeta(name) + ` <span class="muted">watch</span>.*?<td>([^<]*)</td>\s*<td>(?:<code>|<span class="muted">none)`).FindStringSubmatch(w.Body.String())
	if b := w.Body.String(); strings.Contains(b, "%!") || cell == nil || regexp.MustCompile(`^[0-9.]+(ms|s|m[0-9.]*s?)$`).FindString(cell[1]) == "" {
		t.Fatalf("late cell %q; watches part: %s", cell, b)
	}
}

// engineMatches: the Health tab's workflow counts equal what DBOS lists workflow by workflow, the work
// that waits on a person is counted, the later look is queued, upkeep is on the Activity tab's
// schedule table with its next fire, and both render.
func engineMatches(t *testing.T, l *liveTown) {
	t.Helper()
	d := l.srv.Core.F.Ctx
	e, err := l.srv.Workflows(context.Background())
	if err != nil || len(e.Workflows) != 8 {
		t.Fatalf("workflows: %v %+v", err, e.Workflows)
	}
	count := func(name string, opts ...dbos.ListWorkflowsOption) int {
		ws, err := dbos.ListWorkflows(d, append(opts, dbos.WithFilterName(name), dbos.WithFilterLoadInput(false), dbos.WithFilterLoadOutput(false))...)
		if err != nil {
			t.Fatal(err)
		}
		return len(ws)
	}
	for _, r := range e.Workflows {
		queued := count(r.Name, dbos.WithFilterStatus(dbos.WorkflowStatusEnqueued, dbos.WorkflowStatusDelayed))
		running := count(r.Name, dbos.WithFilterStatus(dbos.WorkflowStatusPending))
		day := dbos.WithFilterCompletedAfter(time.Now().Add(-24 * time.Hour))
		failed := count(r.Name, dbos.WithFilterStatus(dbos.WorkflowStatusError, dbos.WorkflowStatusMaxRecoveryAttemptsExceeded), day)
		done := count(r.Name, dbos.WithFilterStatus(dbos.WorkflowStatusSuccess), day)
		if r.Queued != queued || r.Running != running || r.Failed != failed || r.Done != done {
			t.Fatalf("%s: queued %d running %d failed %d done %d; DBOS lists %d %d %d %d", r.Name, r.Queued, r.Running, r.Failed, r.Done,
				queued, running, failed, done)
		}
		if r.Name == flow.WfWork && r.Person != 1 || r.Name == flow.WfIntake && r.Queued < 1 {
			t.Fatalf("%s: %+v; want the asking work waiting on a person, the later look queued", r.Name, r)
		}
	}
	lane, err := l.srv.watchLane(context.Background())
	var upkeep bool
	for _, s := range lane.Next {
		upkeep = upkeep || s.Kind == "upkeep" && s.Name == flow.ScheduleUpkeep && s.At.After(time.Now())
	}
	part := func(name string) (int, string) {
		w := httptest.NewRecorder()
		view.New(l.srv, "test").Handler().ServeHTTP(w, httptest.NewRequest("GET", "http://127.0.0.1/townhall/part/"+name, nil))
		return w.Code, w.Body.String()
	}
	hc, hb := part("health")
	wc, wb := part("watches")
	if err != nil || !upkeep || hc != 200 || wc != 200 || !strings.Contains(hb, "Waiting on a person") || !strings.Contains(wb, flow.ScheduleUpkeep) {
		t.Fatalf("schedules %+v (%v); health part %d: %s; watches part %d: %s", lane.Next, err, hc, hb, wc, wb)
	}
}

// TestTraceOld: a Thread whose investigations DBOS's history no longer holds says so, and its page
// still shows the town's record.
func TestTraceOld(t *testing.T) {
	l := startLiveTown(t)
	ctx := context.Background()
	if _, err := l.srv.Pool.Exec(ctx, `insert into town.threads (id, key, title, source) values ('th-old', 'shop/old', 'an old one', 'overseer');
		insert into town.investigations (id, thread_id, started_by, goal, outcome, closed_at) values ('ikold01', 'th-old', 'overseer', 'why', 'unanswered', now())`); err != nil {
		t.Fatal(err)
	}
	p, err := l.srv.ThreadPage(ctx, "th-old")
	if err != nil || !p.Trace.Old || len(p.Trace.Rows) != 0 || len(p.Investigations) != 1 {
		t.Fatalf("old thread: %v %+v", err, p.Trace)
	}
	w := httptest.NewRecorder()
	view.New(l.srv, "test").Handler().ServeHTTP(w, httptest.NewRequest("GET", "http://127.0.0.1/threads/th-old", nil))
	if b := w.Body.String(); w.Code != 200 || !strings.Contains(b, "Older than DBOS's history") || !strings.Contains(b, "Investigation ikold01") {
		t.Fatalf("old thread page %d: %s", w.Code, b)
	}

	// an idle town lists every registered queue, with zeros and the runners that serve it
	h, err := l.srv.TownHall(ctx)
	if err != nil {
		t.Fatal(err)
	}
	listed := map[string]client.QueueRow{}
	for _, q := range h.Watches.Queues {
		listed[q.Name] = q
	}
	w = httptest.NewRecorder()
	view.New(l.srv, "test").Handler().ServeHTTP(w, httptest.NewRequest("GET", "http://127.0.0.1/townhall/part/health", nil))
	for _, q := range flow.QueuesOf(l.srv.Town) {
		served := "the core"
		for _, r := range l.srv.Town.Runners {
			if slices.Contains(r.Serves, q) {
				served = r.Name
			}
		}
		row := regexp.MustCompile(`(?s)<b>` + regexp.QuoteMeta(q) + `</b></td><td>0</td><td>0</td>.*?<td>[^<]*` + regexp.QuoteMeta(served))
		if x, ok := listed[q]; !ok || x != (client.QueueRow{Name: q}) || !row.MatchString(w.Body.String()) {
			t.Fatalf("queue %s (%+v, served by %s) on an idle town: %s", q, x, served, w.Body.String())
		}
	}
}

// TestGivenOf: what a run was given is its recorded input; the role and the playbook are the ones
// its prompt names, a worker's role only when it is the run's profile.
func TestGivenOf(t *testing.T) {
	in := flow.StepIn{Task: "ik1.s1.1", Kind: "worker", Profile: "sre", Settings: town.Agent{Model: "sonnet", MaxTurns: 30, MaxUSD: 1}, Uses: []string{"kube"},
		Prompt: "Investigation goal: g\nYour role: other (version 9). The overseer wrote x\n\nYour role: sre (version 3). The overseer wrote how\n" +
			"\nYour step is part of the town's playbook playbook/restarts (Restarts). The Mayor\n"}
	b, _ := json.Marshal(in)
	g := givenOf(dbos.WorkflowStatus{Input: string(b)})
	if g == nil || g.Role != "" || g.Playbook != "playbook/restarts" || g.Model != "sonnet" || g.Prompt != in.Prompt || g.Uses[0] != "kube" {
		t.Fatalf("given %+v", g)
	}
	in.Prompt = "x\nYour role: sre (version 3). The overseer wrote how\n"
	b, _ = json.Marshal(in)
	if g = givenOf(dbos.WorkflowStatus{Input: string(b)}); g.Role != "sre" || g.RoleVersion != 3 {
		t.Fatalf("given %+v", g)
	}
	in = flow.StepIn{Task: "ik1.mayor.1", Kind: "mayor", Profile: "mayor", Prompt: "--- playbook ---\nplaybook/restarts: Restarts\n--- end of playbook ---\n" +
		"The overseer's instructions for you, the Mayor (version 2). They come before"}
	b, _ = json.Marshal(in)
	if g = givenOf(dbos.WorkflowStatus{Input: string(b)}); g.Role != "mayor" || g.RoleVersion != 2 || g.Playbook != "playbook/restarts" {
		t.Fatalf("given %+v", g)
	}
}
