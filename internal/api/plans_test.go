package api

import (
	"context"
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/dbos-inc/dbos-transact-golang/dbos"

	"github.com/asitha-w/pw-town/internal/api/client"
	"github.com/asitha-w/pw-town/internal/flow"
	"github.com/asitha-w/pw-town/internal/plan"
	"github.com/asitha-w/pw-town/internal/town"
)

// askThread is pw ask: a Thread for a question with its investigation started in one request.
func askThread(t *testing.T, l *liveTown, q string) (threadID, inv string) {
	t.Helper()
	var tp Thread
	if err := post(context.Background(), l.session, "/v1/threads", map[string]any{"title": q, "ask": q}, &tp); err != nil {
		t.Fatal(err)
	}
	if tp.Investigation == nil {
		t.Fatalf("pw ask started no investigation: %+v", tp)
	}
	return tp.ID, *tp.Investigation
}

// TestPlanSubmit: the Mayor cannot plan, so the investigation waits for yours. A submit whose
// commit fails leaves the row open and the plan is accepted again; the same plan twice is
// delivered once and the second is refused (409, exit 1 in pw). The work log lists every step,
// call and inbox row in time order.
func TestPlanSubmit(t *testing.T) {
	l := startLiveTown(t)
	ctx := context.Background()
	fs := startFakeSteps(t, l, func(in flow.StepIn, n int) flow.StepOut {
		switch promptKind(in.Prompt) {
		case ":plan":
			if !strings.Contains(in.Prompt, "Connections (uses:, connection:): gh (gh), kube (kubectl)") {
				return flow.StepOut{Outcome: "failed", Reason: "the plan turn does not say what the town offers: " + in.Prompt}
			}
			return flow.StepOut{Outcome: "failed", Reason: "claude-limited"}
		case ":judge":
			return result(map[string]any{"verdict": "answer", "answer": "the pods are fine", "evidence": []map[string]string{{"node": "system/shop", "note": "n"}}})
		}
		return finding("pods are fine", 0.9)
	})
	threadID, id := askThread(t, l, "why is shop slow")
	row := waitRow(t, l, threadID, "plan")
	planPath := "/v1/investigations/" + id + "/plan"
	if err := post(ctx, l.session, planPath, map[string]string{"text": "ok"}, nil); err == nil || status(t, err) != 400 {
		t.Fatalf("ok with nothing proposed: %v", err)
	}
	if err := post(ctx, l.session, planPath, map[string]string{"text": "goal: g\nsteps:\n  - {id: A, do: agent, uses: [nope], prompt: p}"}, nil); err == nil ||
		status(t, err) != 400 || !strings.Contains(err.Error(), `no connection "nope"`) {
		t.Fatalf("a refused plan: %v", err)
	}
	good := "goal: why is shop slow\nsteps:\n  - {id: A, do: agent, uses: [kube], prompt: look at the pods}\n" +
		"  - {id: B, do: agent, uses: [kube], prompt: list the pods}\n"
	var once sync.Once
	l.srv.Core.Hook = func(p string) {
		if p == "plan-before-commit" {
			once.Do(func() { panic(http.ErrAbortHandler) })
		}
	}
	if err := post(ctx, l.session, planPath, map[string]string{"text": good}, nil); err == nil {
		t.Fatal("the submit whose commit failed succeeded")
	}
	var plans int
	l.srv.Pool.QueryRow(ctx, `select count(*) from town.plans where investigation = $1`, id).Scan(&plans)
	if again := waitRow(t, l, threadID, "plan"); again.ID != row.ID || plans != 0 {
		t.Fatalf("after a failed commit: row %s (want %s), %d plans", again.ID, row.ID, plans)
	}
	if err := post(ctx, l.session, planPath, map[string]string{"text": good}, nil); err != nil {
		t.Fatal(err)
	}
	err := post(ctx, l.session, planPath, map[string]string{"text": good}, nil)
	if err == nil || status(t, err) != 409 || !strings.Contains(err.Error(), "not waiting for a plan") {
		t.Fatalf("the second submit: %v", err)
	}
	if out := awaitInvestigation(t, l.srv.Core.F.Ctx, id); out.Outcome != "answered" {
		t.Fatalf("outcome %+v", out)
	}
	if tw := fs.twice(); len(tw) > 0 {
		t.Fatalf("ran twice: %v", tw)
	}
	var by string
	l.srv.Pool.QueryRow(ctx, `select written_by from town.plans where investigation = $1 and version = 1`, id).Scan(&by)
	if by != "session" {
		t.Fatalf("plan v1 written by %q", by)
	}
	if err := l.srv.checkMore(ctx, id, []plan.Step{{ID: "A", Do: "agent", Prompt: "again"}}); err == nil || !strings.Contains(err.Error(), "used twice") {
		t.Fatalf("a judge's step reusing an id: %v", err)
	}

	var wl client.WorkLog
	if _, err := l.session.Do(ctx, "GET", "/v1/investigations/"+id, nil, &wl); err != nil {
		t.Fatal(err)
	}
	var refs []string
	for i, e := range wl.Entries {
		refs = append(refs, e.Kind+":"+e.Ref)
		if i > 0 && e.At.Before(wl.Entries[i-1].At) {
			t.Fatalf("entries out of order at %d: %+v", i, wl.Entries)
		}
	}
	var tasks []string
	rows, _ := l.srv.Pool.Query(ctx, `select id from town.tasks where investigation = $1`, id)
	for rows.Next() {
		var x string
		rows.Scan(&x)
		tasks = append(tasks, "step:"+x)
	}
	rows.Close()
	want := append(tasks, "start:"+id, "plan:v1", "inbox:"+row.ID, "reply:"+row.ID, "end:"+id)
	for _, w := range want {
		if !slices.Contains(refs, w) {
			t.Fatalf("work log lacks %s: %v", w, refs)
		}
	}
	var limited int
	l.srv.Pool.QueryRow(ctx, `select count(*) from town.tasks where investigation = $1 and fail_reason = 'claude-limited'`, id).Scan(&limited)
	if len(tasks) != 5 || limited != 2 { // two failed plan turns (each saw the town's offer), A, B, the judge
		t.Fatalf("tasks %v, %d failed as claude-limited", tasks, limited)
	}
}

// TestAnswerOverride: pw answer on an investigation that waits for a plan ends it with your answer:
// the plan row is withdrawn, the workflow cancelled, the Thread answered.
func TestAnswerOverride(t *testing.T) {
	l := startLiveTown(t)
	ctx := context.Background()
	startFakeSteps(t, l, func(in flow.StepIn, n int) flow.StepOut {
		return flow.StepOut{Outcome: "failed", Reason: "claude-limited"}
	})
	threadID, id := askThread(t, l, "is the disk full")
	row := waitRow(t, l, threadID, "plan")
	if err := post(ctx, l.session, "/v1/investigations/"+id+"/answer", map[string]any{"text": "yes, /var is full", "decide": true}, nil); err != nil {
		t.Fatal(err)
	}
	var outcome, by, answer, rowState, tstate string
	l.srv.Pool.QueryRow(ctx, `select i.outcome, i.answered_by, t.answer, t.work, (select state from town.inbox where id = $2)
		from town.investigations i join town.threads t on t.id = i.thread_id where i.id = $1`, id, row.ID).Scan(&outcome, &by, &answer, &tstate, &rowState)
	if outcome != "answered" || by != "session" || answer != "yes, /var is full" || tstate != "idle" || rowState != "withdrawn" {
		t.Fatalf("investigation %s by %s, thread %s %q, plan row %s", outcome, by, tstate, answer, rowState)
	}
	for deadline := time.Now().Add(20 * time.Second); ; time.Sleep(200 * time.Millisecond) {
		h, _ := dbos.RetrieveWorkflow[flow.InvestigationOut](l.srv.Core.F.Ctx, id)
		s, err := h.GetStatus()
		if err == nil && s.Status == dbos.WorkflowStatusCancelled {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("workflow status %v", s.Status)
		}
	}
	if err := post(ctx, l.session, "/v1/investigations/"+id+"/plan", map[string]string{"text": "ok"}, nil); err == nil || status(t, err) != 409 {
		t.Fatalf("a plan for an answered investigation: %v", err)
	}
	var d map[string]any
	var details []byte
	l.srv.Pool.QueryRow(ctx, `select details from town.threads where id = $1`, threadID).Scan(&details)
	json.Unmarshal(details, &d)
	if d["decide"] != true {
		t.Fatalf("details %s", details)
	}
}

// A command step has no task row; the Mayor must still be able to cite its call (found in the
// first run with real Claude: the judge could never answer a plan made only of commands).
func TestMayorCitesCommandCalls(t *testing.T) {
	l := startLiveTown(t)
	ctx := context.Background()
	for _, q := range []string{
		`insert into town.threads (id, key, title, source) values ('th-cite', 'ask/cite', 't', 'overseer')`,
		`insert into town.investigations (id, thread_id, started_by, goal, outcome) values ('ikc0001', 'th-cite', 'overseer', 'g', 'stopped')`,
		`insert into town.tasks (id, kind, investigation, step, attempt, queue, profile, token_hash, scope, expires_at)
			values ('ikc0001.mayor.1', 'step', 'ikc0001', 'mayor', 1, 'agents:staff', 'mayor', '', '{}', now() + interval '1 hour')`,
		`insert into town.tool_calls (id, asked_by, asked_kind, connection, tool, decision, started_at)
			values ('call-ikc0001.A.1', 'ikc0001.A.1', 'step', 'kube', 'kubectl', 'allowed', now()),
			       ('call-ikc00012.A.1', 'ikc00012.A.1', 'step', 'kube', 'kubectl', 'allowed', now())`,
	} {
		if _, err := l.srv.Pool.Exec(ctx, q); err != nil {
			t.Fatal(err)
		}
	}
	rtok, _ := town.ReadSecret(l.dir, town.TokenFile("runner"))
	var claim struct{ Token string }
	if err := post(ctx, client.New(l.session.URL, rtok), "/v1/tasks/ikc0001.mayor.1/claim", nil, &claim); err != nil {
		t.Fatal(err)
	}
	verdict := func(call string) error {
		return post(ctx, client.New(l.session.URL, claim.Token), "/v1/tasks/self/result", map[string]any{
			"verdict": "answer", "action": "none", "answer": "a", "evidence": []map[string]string{{"call": call, "note": "n"}}, "playbook": map[string]string{"none": "a one-off"}}, nil)
	}
	// another investigation's call, even one whose id starts the same, is not this one's
	if err := verdict("call-ikc00012.A.1"); err == nil || !strings.Contains(err.Error(), "is not a call of this task") {
		t.Fatalf("a foreign call cited: %v", err)
	}
	if err := verdict("call-ikc0001.A.1"); err != nil && strings.Contains(err.Error(), "is not a call of this task") {
		t.Fatalf("the command step's call: %v", err)
	}
}
