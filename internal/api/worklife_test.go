package api

import (
	"context"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/dbos-inc/dbos-transact-golang/dbos"

	"github.com/asitha-w/pw-town/internal/api/client"
	"github.com/asitha-w/pw-town/internal/flow"
	"github.com/asitha-w/pw-town/internal/town"
)

// lifeRunner is a runner process serving the agents queues whose agent workflow answers from the
// test's script. A worker run asks the broker for one command with its run token, in its work
// folder, and reports its cost with the runner token, as a real run does.
func lifeRunner(t *testing.T, l *liveTown, judge func(goal string, n int) map[string]any) {
	t.Helper()
	cfg, err := town.Load(l.dir)
	if err != nil {
		t.Fatal(err)
	}
	rtok, _ := town.ReadSecret(l.dir, town.TokenFile("runner"))
	rc := client.New(l.url, rtok)
	var mu sync.Mutex
	judged := map[string]int{}
	step := func(ctx dbos.Context, in flow.StepIn) (flow.StepOut, error) {
		run, _ := dbos.GetWorkflowID(ctx)
		goal := "shop"
		if strings.Contains(in.Prompt, "disk") {
			goal = "disk"
		}
		switch {
		case in.Kind == "mayor" && strings.HasPrefix(in.Prompt, "Write the plan"):
			return result(map[string]any{"plan": map[string]any{"goal": "look at " + goal,
				"steps": []map[string]any{{"id": "A", "do": "agent", "prompt": "look at the " + goal, "uses": []string{"kube"}}}}}), nil
		case in.Kind == "mayor":
			mu.Lock()
			n := judged[goal]
			judged[goal]++
			mu.Unlock()
			return result(judge(goal, n)), nil
		}
		var claim struct {
			Token string `json:"token"`
		}
		if _, err := rc.Do(ctx, "POST", "/v1/runs/"+run+"/claim", nil, &claim); err != nil {
			return flow.StepOut{Outcome: "failed", Reason: "claim: " + err.Error()}, nil
		}
		os.MkdirAll(filepath.Join(l.dir, town.WorkDir, run), 0o777)
		var call client.Call
		if _, err := client.New(l.url, claim.Token).Do(ctx, "POST", "/v1/calls", client.Call{Tool: "kubectl", Argv: []string{"get", "nodes"}}, &call); err != nil || call.State != "done" {
			return flow.StepOut{Outcome: "failed", Reason: fmt.Sprintf("call: %v %+v", err, call)}, nil
		}
		if _, err := rc.Do(ctx, "POST", "/v1/runs/"+run+"/usage", map[string]any{"model": "m", "cost_usd": 0.25}, nil); err != nil {
			return flow.StepOut{Outcome: "failed", Reason: "usage: " + err.Error()}, nil
		}
		return finding(goal+" looked at", 0.9), nil
	}
	f, err := flow.Launch(context.Background(), flow.Options{ExecutorID: "life-steps", DatabaseURL: l.dbURL,
		Listen: slices.DeleteFunc(flow.QueuesOf(cfg), func(q string) bool { return !strings.HasPrefix(q, "agents") }), Town: cfg,
		Logger: slog.New(slog.DiscardHandler), Register: func(d dbos.Context) { dbos.RegisterWorkflow(d, step, dbos.WithWorkflowName(flow.WfAgent)) }})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(f.Shutdown)
}

// waits is the inbox: the open waits, as the core's cache holds them.
func waits(t *testing.T, l *liveTown) []client.Wait {
	t.Helper()
	var ws []client.Wait
	if _, err := l.session.Do(context.Background(), "GET", "/v1/inbox", nil, &ws); err != nil {
		t.Fatal(err)
	}
	return ws
}

// awaitWait waits for the open wait of a Work whose question holds q.
func awaitWait(t *testing.T, l *liveTown, work, q string) client.Wait {
	t.Helper()
	for deadline := time.Now().Add(60 * time.Second); time.Now().Before(deadline); time.Sleep(100 * time.Millisecond) {
		for _, w := range waits(t, l) {
			if w.Work == work && strings.Contains(w.Question, q) {
				return w
			}
		}
	}
	t.Fatalf("no wait of %s asking %q; open: %+v", work, q, waits(t, l))
	return client.Wait{}
}

func reply(l *liveTown, item, text string) error {
	return post(context.Background(), l.session, "/v1/inbox/"+item+"/reply", map[string]string{"text": text}, nil)
}

// awaitWork waits for a Work's workflow to end and returns its outcome.
func awaitWork(t *testing.T, l *liveTown, id string) flow.WorkOut {
	t.Helper()
	h, err := dbos.RetrieveWorkflow[flow.WorkOut](l.srv.Core.F.Ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	out, err := h.GetResult(dbos.WithHandleTimeout(120 * time.Second))
	if err != nil {
		t.Fatalf("work %s: %v", id, err)
	}
	return out
}

// finished checks what a finished Work leaves: no row, its knowledge node with what it learned
// linked to its system, its cost and call records, and its runs in DBOS with input and output.
func finished(t *testing.T, l *liveTown, id, short, learned, system string, runs int) {
	t.Helper()
	ctx, pool := context.Background(), l.srv.Pool
	var rows, cost, calls, entries, linked int
	pool.QueryRow(ctx, `select count(*) from town.work where id = $1`, id).Scan(&rows)
	pool.QueryRow(ctx, `select count(*) filter (where kind = 'cost'), count(*) filter (where kind = 'call') from town.record where work = $1`, id).Scan(&cost, &calls)
	pool.QueryRow(ctx, `select count(*) from knowledge.entries where node_id = $1 and text like '%' || $2 || '%'`, "work/"+short, learned).Scan(&entries)
	pool.QueryRow(ctx, `select count(*) from knowledge.edges where src = $1 and dst = $2`, "work/"+short, system).Scan(&linked)
	if rows != 0 || cost < 1 || calls < 1 || entries < 1 || linked != 1 {
		t.Fatalf("%s: row %d, cost records %d, call records %d, knowledge entries %d, link to %s %d", id, rows, cost, calls, entries, system, linked)
	}
	kids, err := dbos.ListWorkflows(l.srv.Core.F.Ctx, dbos.WithFilterParentWorkflowID(id), dbos.WithFilterLoadInput(true), dbos.WithFilterLoadOutput(true))
	if err != nil || len(kids) != runs {
		t.Fatalf("%s: %d runs, want %d: %v", id, len(kids), runs, err)
	}
	for _, k := range kids {
		var run string
		pool.QueryRow(ctx, `select coalesce(town.id_of('run', $1), '')`, k.ID).Scan(&run)
		if k.Name != flow.WfAgent || k.Input == nil || k.Output == nil || !strings.HasPrefix(run, "run-") {
			t.Fatalf("run %s (%s, %s): input %v output %v", k.ID, k.Name, run, k.Input, k.Output)
		}
	}
}

// TestWorkLife is the life of a Work, from a watch's finding and from an ask, to its knowledge.
func TestWorkLife(t *testing.T) {
	l := startLiveTown(t)
	ctx, pool := context.Background(), l.srv.Pool
	for _, n := range []string{"system/disk", "system/shop"} {
		if _, err := pool.Exec(ctx, `insert into knowledge.nodes (id, type, title, updated_by) values ($1, 'system', $1, 'test')`, n); err != nil {
			t.Fatal(err)
		}
	}
	lifeRunner(t, l, func(goal string, n int) map[string]any {
		if goal == "shop" {
			return map[string]any{"verdict": "answer", "action": "none", "answer": "shop is slow: the cache is cold",
				"evidence": []map[string]string{{"node": "system/shop", "note": "n"}}, "playbook": map[string]string{"none": "one-off"}}
		}
		if n == 0 {
			return map[string]any{"verdict": "ask", "question": "May I grow the disk by 10 GB?", "why": "it is 95% full"}
		}
		return map[string]any{"verdict": "answer", "action": "direction", "answer": "Decide when to grow the disk: it is 95% full and you said yes.",
			"evidence": []map[string]string{{"node": "system/disk", "note": "n"}}, "playbook": map[string]string{"none": "one-off"}}
	})

	// A watch's finding starts a Work; the same finding again is news to it, never a second Work.
	out := filepath.Join(t.TempDir(), "out")
	os.WriteFile(out, []byte(`{"key": "disk/node-1", "summary": "disk 95% full on node-1", "nodes": ["system/disk"]}`+"\n"), 0o644)
	addWatch(t, l, "disk", 1, "active", fmt.Sprintf("#!/bin/sh\n# pw-watch: disk\n# every: 1m\ncat %s\n", out))
	tick(t, l, flow.WatchTickIn{Name: "disk", Kind: "tick"})
	var id, short string
	if err := pool.QueryRow(ctx, `select id, town.id_of('work', id) from town.work where key = 'disk/node-1'`).Scan(&id, &short); err != nil {
		t.Fatalf("no Work for the finding: %v", err)
	}
	first := awaitWait(t, l, id, "disk 95% full")
	if !strings.HasPrefix(first.Item, "item-") || !slices.Equal(first.Options, []string{"investigate", "done"}) {
		t.Fatalf("first wait %+v", first)
	}
	tick(t, l, flow.WatchTickIn{Name: "disk", Kind: "tick"})
	for deadline := time.Now().Add(30 * time.Second); ; time.Sleep(100 * time.Millisecond) {
		var seen int
		pool.QueryRow(ctx, `select coalesce((state->'news'->>'seen')::int, 0) from town.work where id = $1`, id).Scan(&seen)
		if seen == 1 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the finding's news never reached the waiting Work")
		}
	}
	var works int
	pool.QueryRow(ctx, `select count(*) from town.work`).Scan(&works)
	ws, _ := dbos.ListWorkflows(l.srv.Core.F.Ctx, dbos.WithFilterName(flow.WfWork), dbos.WithFilterLoadInput(false))
	if works != 1 || len(ws) != 1 || awaitWait(t, l, id, "disk 95% full").Item != first.Item {
		t.Fatalf("after the second tick: %d rows, %d Work workflows, waits %+v", works, len(ws), waits(t, l))
	}

	// The overseer picks it up: the Mayor plans, a worker runs, the Mayor asks.
	if err := reply(l, first.Item, "investigate"); err != nil {
		t.Fatal(err)
	}
	ask := awaitWait(t, l, id, "grow the disk")
	if err := reply(l, first.Item, "investigate"); status(t, err) != http.StatusConflict {
		t.Fatalf("a late reply to an answered wait: %v", err)
	}
	// the wait is in DBOS alone: a cache rebuilt from nothing has it again, and the check reports
	// the difference
	l.srv.Core.Waits.Forget()
	if len(waits(t, l)) != 0 {
		t.Fatal("the cache was not emptied")
	}
	diff, err := l.srv.Core.CheckWaits(ctx)
	if err != nil || len(diff) != 1 {
		t.Fatalf("check: %v %v", diff, err)
	}
	if got := awaitWait(t, l, id, "grow the disk"); got.Item != ask.Item || got.Since.IsZero() {
		t.Fatalf("rebuilt %+v, was %+v", got, ask)
	}
	h, err := l.srv.Hall(ctx)
	if err != nil || len(h.Inbox) != 1 || h.Inbox[0].WorkID != short || !slices.Contains(h.Inbox[0].Replies, "pw reply "+ask.Item+` "<your answer>"`) ||
		len(h.Works) != 1 || h.Works[0].ID != short || len(h.Works[0].Waits) != 1 || len(h.Schedules) != 2 || h.Schedules[0].Every != "1m" || h.Schedules[0].Last == nil || h.Town.NeedYou != 1 {
		t.Fatalf("the Town Hall while it asks: %+v %v", h, err)
	}
	if err := reply(l, ask.Item, "yes"); err != nil {
		t.Fatal(err)
	}
	if err := reply(l, ask.Item, "no"); status(t, err) != http.StatusConflict {
		t.Fatalf("a second reply to the same item: %v", err)
	}
	// The answer asks the overseer to act; the finding goes meanwhile, and the Work ends.
	awaitWait(t, l, id, "Decide when to grow the disk")
	os.WriteFile(out, nil, 0o644)
	tick(t, l, flow.WatchTickIn{Name: "disk", Kind: "tick"})
	if o := awaitWork(t, l, id); o.Outcome != "answered" || o.Reason != "gone" {
		t.Fatalf("outcome %+v", o)
	}
	if len(waits(t, l)) != 0 {
		t.Fatalf("waits left: %+v", waits(t, l))
	}
	finished(t, l, id, short, "you said yes", "system/disk", 4) // plan, A, two judge turns
	workPage(t, l, short, id)

	// An overseer's ask starts a Work of its own.
	var w client.Work
	if err := post(ctx, l.session, "/v1/work", map[string]any{"ask": "why is shop slow", "nodes": []string{"system/shop"}}, &w); err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(w.ID, "work-") || w.Ref == "" {
		t.Fatalf("ask started %+v", w)
	}
	if o := awaitWork(t, l, w.Ref); o.Outcome != "answered" {
		t.Fatalf("ask outcome %+v", o)
	}
	finished(t, l, w.Ref, w.ID, "the cache is cold", "system/shop", 3)

	// A proposal waits for the overseer the same way: a job proposed, approved by a reply.
	if err := post(ctx, l.session, "/v1/defs", map[string]string{"kind": "job",
		"body": "# pw-job: budget\n# every: 6h\n# role: investigator\nCheck the shop's error budget.\n"}, nil); err != nil {
		t.Fatal(err)
	}
	var prop client.Wait
	for deadline := time.Now().Add(30 * time.Second); prop.Item == "" && time.Now().Before(deadline); time.Sleep(100 * time.Millisecond) {
		for _, x := range waits(t, l) {
			if slices.Equal(x.Options, []string{"approve", "reject"}) && strings.Contains(x.Question, "budget") {
				prop = x
			}
		}
	}
	if prop.Item == "" {
		t.Fatalf("no approval wait: %+v", waits(t, l))
	}
	if ds, err := l.srv.Definitions(ctx); err != nil || len(ds) != 2 || ds[0].Kind != "watch" || ds[1].Proposal == nil || ds[1].Proposal.Item != prop.Item {
		t.Fatalf("Definitions with a proposal waiting: %+v %v", ds, err)
	}
	if err := reply(l, prop.Item, "approve"); err != nil {
		t.Fatal(err)
	}
	for deadline := time.Now().Add(30 * time.Second); ; time.Sleep(100 * time.Millisecond) {
		var state string
		pool.QueryRow(ctx, `select state from town.defs where kind = 'job' and name = 'budget'`).Scan(&state)
		if state == "active" {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("job state %q after the approval", state)
		}
	}
}

// workPage checks a finished Work as the page and pw show read it: found by its id, with its
// record, its knowledge node, its runs from DBOS with what each was given and its steps, and its
// story with the overseer's reply; the page renders it.
func workPage(t *testing.T, l *liveTown, short, ref string) {
	t.Helper()
	ctx := context.Background()
	h, err := l.srv.Hall(ctx)
	if err != nil || len(h.Finished) == 0 || h.Finished[0].Ref != ref || h.Finished[0].Node != "work/"+short {
		t.Fatalf("finished: %+v %v", h.Finished, err)
	}
	for _, id := range []string{short, ref, h.Finished[0].Record} {
		p, err := l.srv.WorkPage(ctx, id)
		if err != nil || p.Live || p.Record == nil || p.Node != "work/"+short || len(p.Runs) != 4 {
			t.Fatalf("%s: %+v %v", id, p, err)
		}
		var given, steps, calls int
		for _, r := range p.Runs {
			if r.Given != nil && r.Given.Prompt != "" {
				given++
			}
			if len(r.Steps) > 0 {
				steps++
			}
			calls += len(r.Calls)
		}
		var said []string
		for _, s := range p.Story {
			said = append(said, s.What+":"+s.Text)
		}
		story := strings.Join(said, "\n")
		if given != 4 || calls != 1 || !strings.Contains(story, "asked:May I grow the disk") || !strings.Contains(story, "replied:yes") || !strings.HasPrefix(story, "start:") ||
			!strings.Contains(story, "finished:answered gone") {
			t.Fatalf("%s: given %d, steps %d, calls %d, story\n%s", id, given, steps, calls, story)
		}
	}
	if _, err := l.srv.WorkPage(ctx, "work-999"); err == nil {
		t.Fatal("an unknown Work was found")
	}
	req := httptest.NewRequest("GET", "http://127.0.0.1/work/"+short, nil)
	rec := httptest.NewRecorder()
	l.srv.Handler().ServeHTTP(rec, req)
	if rec.Code != 200 || !strings.Contains(rec.Body.String(), "What it was given") || !strings.Contains(rec.Body.String(), "How it ended") {
		t.Fatalf("the Work page: %d", rec.Code)
	}
}
