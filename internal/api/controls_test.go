package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/dbos-inc/dbos-transact-golang/dbos"

	"github.com/asitha-w/pw-town/internal/api/client"
	"github.com/asitha-w/pw-town/internal/flow"
)

// rowControls is a trace row's controls, by workflow id, as the Thread page reads them.
func rowControls(t *testing.T, l *liveTown, threadID, id string) []client.Control {
	t.Helper()
	p, err := l.srv.ThreadPage(context.Background(), threadID)
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range p.Trace.Rows {
		if r.ID == id {
			return r.Controls
		}
		if len(r.Controls) > 0 && !(r.Name == flow.WfWork || strings.HasSuffix(r.ID, ".later")) {
			t.Fatalf("a %s row shows %v", r.Name, r.Controls)
		}
	}
	t.Fatalf("no row %s on %s", id, threadID)
	return nil
}

// schedControls is a schedule row's controls in the Activity tab's table of what is on a schedule.
func schedControls(t *testing.T, l *liveTown, sched string) []client.Control {
	t.Helper()
	lane, err := l.srv.watchLane(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	for _, s := range lane.Next {
		if s.Kind+":"+s.Name == sched {
			return s.Controls
		}
		if s.Kind == "upkeep" && len(s.Controls) > 0 {
			t.Fatalf("upkeep shows %v", s.Controls)
		}
	}
	t.Fatalf("no schedule %s", sched)
	return nil
}

func wantControls(t *testing.T, what string, got []client.Control, want ...client.Control) {
	t.Helper()
	if !slices.Equal(got, want) {
		t.Fatalf("%s shows %v, want %v", what, got, want)
	}
}

// steer runs a shown control's call with the session's token; the code it got.
func steer(t *testing.T, l *liveTown, c client.Control, out any) int {
	t.Helper()
	_, err := l.session.Do(context.Background(), "POST", c.Path, nil, out)
	var e *client.Error
	if errors.As(err, &e) {
		return e.Status
	}
	if err != nil {
		t.Fatal(err)
	}
	return 200
}

func awaitStatus(t *testing.T, l *liveTown, id string, st dbos.WorkflowStatusType) {
	t.Helper()
	for deadline := time.Now().Add(60 * time.Second); time.Now().Before(deadline); time.Sleep(100 * time.Millisecond) {
		ws, _ := dbos.ListWorkflows(l.srv.Core.F.Ctx, dbos.WithFilterWorkflowIDs(id), dbos.WithFilterLoadInput(false), dbos.WithFilterLoadOutput(false))
		if len(ws) == 1 && ws[0].Status == st {
			return
		}
	}
	ws, _ := dbos.ListWorkflows(l.srv.Core.F.Ctx, dbos.WithFilterWorkflowIDs(id), dbos.WithFilterLoadInput(false), dbos.WithFilterLoadOutput(false))
	steps, _ := dbos.GetWorkflowSteps(l.srv.Core.F.Ctx, id, dbos.WithStepsLoadOutput(false))
	var b strings.Builder
	for _, x := range steps {
		fmt.Fprintf(&b, "\n %d %s %v %s", x.StepID, x.StepName, x.Error, x.ChildWorkflowID)
	}
	if len(ws) == 1 {
		fmt.Fprintf(&b, "\nstatus %s err %v attempts %d queue %s", ws[0].Status, ws[0].Error, ws[0].Attempts, ws[0].QueueName)
	}
	t.Fatalf("%s never became %s:%s", id, st, b.String())
}

// TestControls: each command the page shows does what it says against DBOS and the town's tables,
// is refused once its state has passed, and is no longer shown then. Failed work is reinvestigated
// (resumed from its record); running work is stopped; a pending later look is cancelled and, run
// anyway, starts nothing; a watch's and a job's schedule fire, pause and resume; with the kill
// switch on, fire is neither shown nor taken. Every control leaves a record without ids.
func TestControls(t *testing.T) {
	l := startLiveTown(t)
	ctx, d := context.Background(), l.srv.Core.F.Ctx
	var judge atomic.Value
	judge.Store("answer")
	fs := startFakeSteps(t, l, func(in flow.StepIn, n int) flow.StepOut {
		switch {
		case in.Kind == "mayor" && promptKind(in.Prompt) == ":plan" && strings.Contains(in.Prompt, "shop/asks"):
			return result(map[string]any{"plan": map[string]any{"goal": "g", "steps": []map[string]any{{"id": "Q", "do": "ask", "question": "which shop?"}}}})
		case in.Kind == "mayor" && promptKind(in.Prompt) == ":plan":
			return result(map[string]any{"plan": map[string]any{"goal": "g", "steps": []map[string]any{{"id": "A", "do": "agent", "prompt": "look"}}}})
		case in.Kind == "mayor" && judge.Load() == "later":
			return result(map[string]any{"verdict": "later", "after": "1h", "why": "the rollout is still going"})
		case in.Kind == "mayor":
			return result(map[string]any{"verdict": "answer", "answer": "rescheduled", "evidence": []map[string]string{{"node": "system/shop", "note": "n"}}})
		}
		return finding("seen", 0.9)
	})

	// failed work: reinvestigate resumes it from its record
	var crash atomic.Bool
	crash.Store(true)
	l.srv.Core.Hook = func(p string) {
		if p == "unit:"+flow.UnitKnow && crash.CompareAndSwap(true, false) {
			panic("the core fell over")
		}
	}
	failThread, inv := openThread(t, l, "shop/fail")
	awaitStatus(t, l, inv, dbos.WorkflowStatusError)
	wantControls(t, "failed work", rowControls(t, l, failThread, inv), client.ReinvestigateControl(failThread))
	var re map[string]string
	if code := steer(t, l, client.ReinvestigateControl(failThread), &re); code != 200 || re["investigation"] != inv {
		t.Fatalf("reinvestigate: %d %v, want %s resumed", code, re, inv)
	}
	awaitStatus(t, l, inv, dbos.WorkflowStatusSuccess)
	if o := awaitInvestigation(t, d, inv); o.Outcome != "answered" {
		t.Fatalf("the resumed work: %+v", o)
	}
	var twice int
	l.srv.Pool.QueryRow(ctx, `select count(*) - count(distinct measures->>'steps_from') from town.telemetry where run = $1`, inv).Scan(&twice)
	if ran := fs.twice(); len(ran) > 0 || twice != 0 {
		t.Fatalf("the resumed work ran %v again; %d unit records twice", ran, twice)
	}
	wantControls(t, "answered work", rowControls(t, l, failThread, inv))

	// running work, waiting on a person: stop
	askThread, inv := openThread(t, l, "shop/asks")
	q := waitRow(t, l, askThread, "question")
	stop := client.StopControl(inv)
	wantControls(t, "running work", rowControls(t, l, askThread, inv), stop)
	var st map[string]string
	if code := steer(t, l, stop, &st); code != 200 || st["stopped"] != flow.WfWork {
		t.Fatalf("stop: %d %v", code, st)
	}
	awaitStatus(t, l, inv, dbos.WorkflowStatusCancelled)
	var outcome, reason, work, qstate string
	var closed bool
	l.srv.Pool.QueryRow(ctx, `select i.outcome, i.stop_reason, i.closed_at is not null, c.work, (select state from town.inbox where id = $2)
		from town.investigations i join town.threads c on c.id = i.thread_id where i.id = $1`, inv, q.ID).Scan(&outcome, &reason, &closed, &work, &qstate)
	if outcome != "stopped" || reason != "cancelled" || !closed || work != "idle" || qstate != "withdrawn" {
		t.Fatalf("stopped work reads: outcome %s, reason %s, closed %v, thread %s, its question %s", outcome, reason, closed, work, qstate)
	}
	wantControls(t, "stopped work", rowControls(t, l, askThread, inv))
	if code := steer(t, l, stop, nil); code != 409 {
		t.Fatalf("stop again: %d, want 409", code)
	}

	// a pending later look: stop cancels it; run anyway, it starts nothing
	judge.Store("later")
	laterThread, first := openThread(t, l, "shop/later")
	look := first + ".later"
	for deadline := time.Now().Add(90 * time.Second); ; time.Sleep(200 * time.Millisecond) {
		ws, _ := dbos.ListWorkflows(d, dbos.WithFilterWorkflowIDs(look), dbos.WithFilterLoadInput(false), dbos.WithFilterLoadOutput(false))
		if len(ws) == 1 && ws[0].Status == dbos.WorkflowStatusDelayed {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("no later look")
		}
	}
	wantControls(t, "the ended work", rowControls(t, l, laterThread, first))
	wantControls(t, "the pending look", rowControls(t, l, laterThread, look), client.StopControl(first))
	if code := steer(t, l, client.StopControl(first), &st); code != 200 || st["stopped"] != flow.WfIntake {
		t.Fatalf("stop the look: %d %v", code, st)
	}
	awaitStatus(t, l, look, dbos.WorkflowStatusCancelled)
	l.srv.Pool.QueryRow(ctx, `select stop_reason from town.investigations where id = $1`, first).Scan(&reason)
	wantControls(t, "the cancelled look", rowControls(t, l, laterThread, look))
	h, err := dbos.ResumeWorkflow[flow.ApplyOut](d, look, dbos.WithResumeQueue(flow.QueueCore))
	var ran flow.ApplyOut
	if err == nil {
		ran, err = h.GetResult(dbos.WithHandleTimeout(60 * time.Second))
	}
	var invs int
	l.srv.Pool.QueryRow(ctx, `select count(*) from town.investigations where thread_id = $1`, laterThread).Scan(&invs)
	if err != nil || reason != "cancelled" || ran.Outcome != "cancelled" || invs != 1 {
		t.Fatalf("the cancelled look, run anyway: %v %+v; first's reason %s; %d investigations", err, ran, reason, invs)
	}

	// a watch's and a job's schedule
	addWatch(t, l, "zoo", 1, "active", "#!/bin/sh\n# pw-watch: zoo\n# every: 6h\n# respond: \"Find why.\"\ntrue\n")
	if err := post(ctx, l.session, "/v1/defs", map[string]string{"kind": "job",
		"body": "# pw-job: budget\n# every: 6h\n# role: investigator\nCheck the shop's error budget.\n"}, nil); err != nil {
		t.Fatal(err)
	}
	if err := post(ctx, l.session, "/v1/defs/job/budget/activate", map[string]int{"version": 1}, nil); err != nil {
		t.Fatal(err)
	}
	if err := l.srv.Core.SyncSchedules(ctx); err != nil {
		t.Fatal(err)
	}
	for _, k := range [][2]string{{"watch", "zoo"}, {"job", "budget"}} {
		kind, name := k[0], k[1]
		fire, pause, resume := client.DefControl("fire", kind, name), client.DefControl("pause", kind, name), client.DefControl("resume", kind, name)
		wantControls(t, kind+" active", schedControls(t, l, kind+":"+name), fire, pause)
		var fired map[string]string
		if code := steer(t, l, fire, &fired); code != 200 {
			t.Fatalf("fire %s: %d", name, code)
		}
		h, err := dbos.RetrieveWorkflow[any](d, fired["run"])
		if err == nil {
			_, err = h.GetResult(dbos.WithHandleTimeout(90 * time.Second))
		}
		var fires int
		l.srv.Pool.QueryRow(ctx, `select count(*) from town.telemetry where run = $1 and name = $2`, fired["run"], flow.UnitFire).Scan(&fires)
		if err != nil || fires != 1 {
			t.Fatalf("fired %s (%s): %v, %d fire records", name, fired["run"], err, fires)
		}
		if code := steer(t, l, pause, nil); code != 200 {
			t.Fatalf("pause %s: %d", name, code)
		}
		wantControls(t, kind+" paused", schedControls(t, l, kind+":"+name), resume)
		scheds, _ := dbos.ListSchedules(d)
		for _, sc := range scheds {
			if sc.ScheduleName == kind+":"+name && sc.Status != dbos.ScheduleStatusPaused {
				t.Fatalf("%s is %s in DBOS", sc.ScheduleName, sc.Status)
			}
		}
		if code := steer(t, l, fire, nil); code != 409 {
			t.Fatalf("fire a paused %s: %d", name, code)
		}
		if p := l.srv.paused(ctx, kind, name); p == nil || p.At.IsZero() || p.Note != "" {
			t.Fatalf("the pause of %s reads %+v", name, p)
		}
		if code := steer(t, l, resume, nil); code != 200 {
			t.Fatalf("resume %s: %d", name, code)
		}
		wantControls(t, kind+" resumed", schedControls(t, l, kind+":"+name), fire, pause)
		// a pause with a reason keeps it, in one line; resumed again for what follows
		if _, err := l.session.Do(ctx, "POST", pause.Path, map[string]string{"reason": " noisy\n at night "}, nil); err != nil {
			t.Fatal(err)
		}
		if p := l.srv.paused(ctx, kind, name); p == nil || p.Note != "noisy at night" {
			t.Fatalf("the pause of %s with a reason reads %+v", name, p)
		}
		steer(t, l, resume, nil)
	}
	if err := post(ctx, l.session, "/v1/stop", map[string]bool{}, nil); err != nil {
		t.Fatal(err)
	}
	wantControls(t, "watch with the town stopped", schedControls(t, l, "watch:zoo"), client.DefControl("pause", "watch", "zoo"))
	if code := steer(t, l, client.DefControl("fire", "watch", "zoo"), nil); code != 409 {
		t.Fatalf("fire with the town stopped: %d", code)
	}

	// a control's run is what it addressed when that is a definition's name, a fixed word when not
	steer(t, l, client.Control{Path: "/v1/defs/watch/Zoo%3B%20x/fire"}, nil)
	var runs string
	l.srv.Pool.QueryRow(ctx, `select string_agg(distinct run, ' ' order by run) from town.telemetry where kind = $1 and name in ('fire', 'pause')`,
		flow.TelemetryControl).Scan(&runs)
	if runs != "invalid job:budget watch:zoo" {
		t.Fatalf("the controls' runs: %s", runs)
	}

	// the records: one per control call, words only
	rows, err := l.srv.Pool.Query(ctx, `select name, labels from town.telemetry where kind = $1 order by id`, flow.TelemetryControl)
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for rows.Next() {
		var name string
		var labels map[string]string
		rows.Scan(&name, &labels)
		if len(labels) != 2 && !(name == "pause" && len(labels) == 3 && labels["note"] != "") {
			t.Fatalf("control %s labels %v", name, labels)
		}
		got = append(got, fmt.Sprintf("%s/%s/%s", name, labels["target"], labels["outcome"]))
	}
	rows.Close()
	want := []string{"reinvestigate/work/done", "reinvestigate/work/done", "reinvestigate/work/done", "stop/work/done", "stop/work/refused",
		"reinvestigate/work/done", "stop/intake/done"}
	for range 2 {
		want = append(want, "fire/schedule/done", "pause/schedule/done", "fire/schedule/refused", "resume/schedule/done", "pause/schedule/done", "resume/schedule/done")
	}
	want = append(want, "fire/schedule/refused", "fire/schedule/refused")
	if b, _ := json.Marshal(got); !slices.Equal(got, want) {
		t.Fatalf("control records %s\nwant %v", b, want)
	}
}
