package api

import (
	"context"
	"sync/atomic"
	"testing"
	"time"

	"github.com/dbos-inc/dbos-transact-golang/dbos"

	"github.com/asitha-w/pw-town/internal/flow"
)

// Asking again on a Case whose investigation failed resumes that investigation; on one whose
// investigation was cancelled, it ends it and starts a new one.
func TestReinvestigateResumesFailed(t *testing.T) {
	l := startLiveTown(t)
	ctx := context.Background()
	db := l.srv.Pool
	for _, q := range []string{
		`insert into town.cases (id, key, title, source) values ('cs-fail', 'shop/fail', 't', 'overseer'), ('cs-cncl', 'shop/cncl', 't', 'overseer')`,
		`insert into town.investigations (id, case_id, started_by, goal) values ('ikfail1', 'cs-fail', 'overseer', 'g'), ('ikcncl1', 'cs-cncl', 'overseer', 'g')`,
		`insert into dbos.workflow_status (workflow_uuid, status, name, application_version, queue_name, executor_id) values
			('ikfail1', 'ERROR', 'investigation', 'town-8', 'core', 'core'), ('ikcncl1', 'CANCELLED', 'investigation', 'town-8', 'core', 'core')`,
	} {
		if _, err := db.Exec(ctx, q); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	for caseID, same := range map[string]bool{"cs-fail": true, "cs-cncl": false} {
		var out map[string]string
		if err := post(ctx, l.session, "/v1/cases/"+caseID+"/reinvestigate", map[string]string{}, &out); err != nil {
			t.Fatal(err)
		}
		old := map[string]string{"cs-fail": "ikfail1", "cs-cncl": "ikcncl1"}[caseID]
		if (out["investigation"] == old) != same {
			t.Errorf("%s: investigation %s, the old one was %s", caseID, out["investigation"], old)
		}
	}
	var outcome string
	db.QueryRow(ctx, `select coalesce(outcome, '') from town.investigations where id = 'ikcncl1'`).Scan(&outcome)
	if outcome != "stopped" {
		t.Errorf("the cancelled investigation is %q, want stopped", outcome)
	}
}

// A work run that really failed (the core fell over inside it) is run again by reinvestigate from
// the step that failed: it answers, no agent ran twice and no unit record is written twice.
func TestReinvestigateRevivesFailedRun(t *testing.T) {
	l := startLiveTown(t)
	ctx, d := context.Background(), l.srv.Core.F.Ctx
	fs := startFakeSteps(t, l, func(in flow.StepIn, n int) flow.StepOut {
		switch {
		case in.Role == "mayor" && promptKind(in.Prompt) == ":plan":
			return result(map[string]any{"plan": map[string]any{"goal": "g", "steps": []map[string]any{{"id": "A", "do": "agent", "prompt": "look"}}}})
		case in.Role == "mayor":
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
	caseID, inv := openCase(t, l, "shop/fail")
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
	if err := post(ctx, l.session, "/v1/cases/"+caseID+"/reinvestigate", map[string]string{}, &out); err != nil || out["investigation"] != inv {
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
