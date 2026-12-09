package api

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"time"

	"github.com/dbos-inc/dbos-transact-golang/dbos"
	"github.com/jackc/pgx/v5"

	"github.com/asitha-w/pw-town/internal/flow"
)

// Asking again on a Thread whose investigation failed resumes that investigation; on one whose
// investigation was cancelled, it ends it and starts a new one. Any other signal (a job's tick,
// an alert, a later look) on the failed one finds it running and revives nothing.
func TestReinvestigateResumesFailed(t *testing.T) {
	l := startLiveTown(t)
	ctx := context.Background()
	db := l.srv.Pool
	for _, q := range []string{
		`insert into town.threads (id, key, title, source) values ('th-fail', 'shop/fail', 't', 'overseer'), ('th-cncl', 'shop/cncl', 't', 'overseer')`,
		`insert into town.investigations (id, thread_id, started_by, goal) values ('ikfail1', 'th-fail', 'overseer', 'g'), ('ikcncl1', 'th-cncl', 'overseer', 'g')`,
		`insert into dbos.workflow_status (workflow_uuid, status, name, application_version, queue_name, executor_id) values
			('ikfail1', 'ERROR', 'investigation', 'town-8', 'core', 'core'), ('ikcncl1', 'CANCELLED', 'investigation', 'town-8', 'core', 'core')`,
	} {
		if _, err := db.Exec(ctx, q); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	for _, sig := range []flow.Signal{{Kind: flow.SigJob, Thread: "th-fail", Job: "j"}, {Kind: flow.SigAlert, Key: "shop/fail", Title: "t"},
		{Kind: flow.SigLater, Thread: "th-fail"}} {
		var sent string
		if err := pgx.BeginFunc(ctx, db, func(tx pgx.Tx) (err error) { sent, err = l.srv.Core.Send(tx, sig); return err }); err != nil {
			t.Fatal(err)
		}
		inv, err := l.srv.Core.Await(sent)
		var status string
		var invs int
		db.QueryRow(ctx, `select status, (select count(*) from town.investigations where thread_id = 'th-fail') from dbos.workflow_status
			where workflow_uuid = 'ikfail1'`).Scan(&status, &invs)
		if !errors.Is(err, flow.ErrRunning) || status != "ERROR" || invs != 1 {
			t.Fatalf("%s on a failed run: %q %v; the run %s, %d investigations", sig.Kind, inv, err, status, invs)
		}
	}
	for threadID, same := range map[string]bool{"th-fail": true, "th-cncl": false} {
		var out map[string]string
		if err := post(ctx, l.session, "/v1/threads/"+threadID+"/reinvestigate", map[string]string{}, &out); err != nil {
			t.Fatal(err)
		}
		old := map[string]string{"th-fail": "ikfail1", "th-cncl": "ikcncl1"}[threadID]
		if (out["investigation"] == old) != same {
			t.Errorf("%s: investigation %s, the old one was %s", threadID, out["investigation"], old)
		}
	}
	var outcome string
	db.QueryRow(ctx, `select coalesce(outcome, '') from town.investigations where id = 'ikcncl1'`).Scan(&outcome)
	if outcome != "stopped" {
		t.Errorf("the cancelled investigation is %q, want stopped", outcome)
	}
}

// An investigation that ends between intake's look at the Thread and its transaction does not hold
// the Thread: the signal starts new work.
func TestIntakeSeesWorkEndInBetween(t *testing.T) {
	l := startLiveTown(t)
	ctx := context.Background()
	db := l.srv.Pool
	if _, err := db.Exec(ctx, `insert into town.threads (id, key, title, source) values ('th-race', 'shop/race', 't', 'overseer');
		insert into town.investigations (id, thread_id, started_by, goal) values ('ikrace1', 'th-race', 'overseer', 'g')`); err != nil {
		t.Fatal(err)
	}
	var once atomic.Bool
	l.srv.Core.Hook = func(p string) {
		if p == "opened" && once.CompareAndSwap(false, true) {
			if _, err := db.Exec(ctx, `update town.investigations set outcome = 'answered', closed_at = now() where id = 'ikrace1'`); err != nil {
				t.Error(err)
			}
		}
	}
	var out map[string]string
	if err := post(ctx, l.session, "/v1/threads/th-race/reinvestigate", map[string]string{}, &out); err != nil || out["investigation"] == "" || out["investigation"] == "ikrace1" {
		t.Fatalf("reinvestigate after the work ended: %v %v", err, out)
	}
	var signal int
	db.QueryRow(ctx, `select count(*) from town.telemetry where thread_id = 'th-race' and name = $1 and labels->>'signal' = 'reinvestigate'`, flow.UnitSignal).Scan(&signal)
	if signal != 1 {
		t.Fatalf("%d records of the signal's unit", signal)
	}
}

// A work run that really failed (the core fell over inside it) is run again by reinvestigate from
// the step that failed: it answers, no agent ran twice and no unit record is written twice.
func TestReinvestigateRevivesFailedRun(t *testing.T) {
	l := startLiveTown(t)
	ctx, d := context.Background(), l.srv.Core.F.Ctx
	fs := startFakeSteps(t, l, func(in flow.StepIn, n int) flow.StepOut {
		switch {
		case in.Kind == "mayor" && promptKind(in.Prompt) == ":plan":
			return result(map[string]any{"plan": map[string]any{"goal": "g", "steps": []map[string]any{{"id": "A", "do": "agent", "prompt": "look"}}}})
		case in.Kind == "mayor":
			return result(map[string]any{"verdict": "answer", "answer": "rescheduled", "evidence": []map[string]string{{"node": "system/shop", "note": "n"}}})
		}
		return finding("seen", 0.9)
	})
	var crash atomic.Bool
	crash.Store(true)
	l.srv.Core.Hook = func(p string) {
		if p == "unit:"+flow.UnitKnow && crash.CompareAndSwap(true, false) {
			panic("the core fell over")
		}
	}
	threadID, inv := openThread(t, l, "shop/fail")
	for deadline := time.Now().Add(60 * time.Second); ; time.Sleep(100 * time.Millisecond) {
		ws, _ := dbos.ListWorkflows(d, dbos.WithFilterWorkflowIDs(inv), dbos.WithFilterLoadInput(false), dbos.WithFilterLoadOutput(false))
		if len(ws) == 1 && ws[0].Status == dbos.WorkflowStatusError {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("%s never failed", inv)
		}
	}
	var out map[string]string
	if err := post(ctx, l.session, "/v1/threads/"+threadID+"/reinvestigate", map[string]string{}, &out); err != nil || out["investigation"] != inv {
		t.Fatalf("reinvestigate: %v %v, want %s resumed", err, out, inv)
	}
	for deadline := time.Now().Add(90 * time.Second); ; time.Sleep(100 * time.Millisecond) {
		ws, _ := dbos.ListWorkflows(d, dbos.WithFilterWorkflowIDs(inv), dbos.WithFilterLoadInput(false), dbos.WithFilterLoadOutput(false))
		if len(ws) == 1 && ws[0].Status == dbos.WorkflowStatusSuccess {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("%s never ran again: %v", inv, ws)
		}
	}
	var outcome string
	var twice int
	l.srv.Pool.QueryRow(ctx, `select coalesce(outcome, '') from town.investigations where id = $1`, inv).Scan(&outcome)
	l.srv.Pool.QueryRow(ctx, `select count(*) - count(distinct measures->>'steps_from') from town.telemetry where run = $1`, inv).Scan(&twice)
	if ran := fs.twice(); outcome != "answered" || len(ran) > 0 || twice != 0 {
		t.Fatalf("the revived run: %s; ran %v again; %d unit records twice", outcome, ran, twice)
	}
}
