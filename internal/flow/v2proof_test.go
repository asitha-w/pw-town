package flow

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/dbos-inc/dbos-transact-golang/dbos"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/asitha-w/pw-town/internal/store/storetest"
	"github.com/asitha-w/pw-town/internal/town"
)

// These tests are the proof stage of V2.md: they check, against a real Postgres and the pinned
// DBOS, that DBOS answers what the v2 design asks of it. They log what they measure (run with -v).

// proofAsker writes a question, waits for its reply on a message name unique to that wait, then
// asks a second question on a second name. The question is a DBOS event (readable from outside)
// and a workflow attribute (searchable with ListWorkflows).
func proofAsker(ctx dbos.Context, _ string) ([]string, error) {
	id, err := dbos.GetWorkflowID(ctx)
	if err != nil {
		return nil, err
	}
	var got []string
	for i, q := range []string{"first question", "second question"} {
		wait := fmt.Sprintf("wait-%d", i+1)
		if err := dbos.SetEvent(ctx, "question", q); err != nil {
			return nil, err
		}
		if err := dbos.SetWorkflowAttributes(ctx, id, map[string]any{"waiting": true, "wait": wait}, dbos.WithMergeAttributes()); err != nil {
			return nil, err
		}
		r, err := dbos.Recv[string](ctx, wait, 10*time.Minute)
		if err != nil {
			return nil, err
		}
		if err := dbos.SetWorkflowAttributes(ctx, id, map[string]any{"waiting": false}, dbos.WithMergeAttributes()); err != nil {
			return nil, err
		}
		got = append(got, r)
	}
	return got, nil
}

type proofIn struct {
	N       int    `json:"n"`
	Payload string `json:"payload"`
}

// proofChild is a run: a step that returns, a step that fails (the run carries on), an answer.
func proofChild(ctx dbos.Context, in proofIn) (string, error) {
	read, err := dbos.RunAsStep(ctx, func(context.Context) (string, error) { return fmt.Sprintf("read %d", in.N), nil },
		dbos.WithStepName("read"))
	if err != nil {
		return "", err
	}
	_, ferr := dbos.RunAsStep(ctx, func(context.Context) (string, error) { return "", errors.New("tool refused") },
		dbos.WithStepName("fails"), dbos.WithStepMaxRetries(0))
	return fmt.Sprintf("%s; %d bytes; fails: %v", read, len(in.Payload), ferr != nil), nil
}

func proofParent(ctx dbos.Context, in proofIn) (int, error) {
	var hs []dbos.WorkflowHandle[string]
	for i := range in.N {
		h, err := dbos.RunWorkflow(ctx, proofChild, proofIn{N: i, Payload: in.Payload})
		if err != nil {
			return 0, err
		}
		hs = append(hs, h)
	}
	for _, h := range hs {
		if _, err := h.GetResult(); err != nil {
			return 0, err
		}
	}
	return len(hs), nil
}

// proofSlowGate holds proofSlow's long step open until the test closes it.
var proofSlowGate = make(chan struct{})

func proofSlow(ctx dbos.Context, _ string) (string, error) {
	if _, err := dbos.RunAsStep(ctx, func(context.Context) (string, error) { return "before", nil }, dbos.WithStepName("before")); err != nil {
		return "", err
	}
	return dbos.RunAsStep(ctx, func(context.Context) (string, error) { <-proofSlowGate; return "agent done", nil },
		dbos.WithStepName("agent"))
}

func proofNoop(_ dbos.Context, s string) (string, error) { return s, nil }

func proofTick(_ dbos.Context, _ dbos.ScheduledWorkflowInput) (any, error) { return nil, nil }

func proofRegister(c dbos.Context) {
	dbos.RegisterWorkflow(c, proofAsker, dbos.WithWorkflowName("proof-asker"))
	dbos.RegisterWorkflow(c, proofChild, dbos.WithWorkflowName("proof-child"))
	dbos.RegisterWorkflow(c, proofParent, dbos.WithWorkflowName("proof-parent"))
	dbos.RegisterWorkflow(c, proofSlow, dbos.WithWorkflowName("proof-slow"))
	dbos.RegisterWorkflow(c, proofNoop, dbos.WithWorkflowName("proof-noop"))
	dbos.RegisterWorkflow(c, proofTick, dbos.WithWorkflowName("proof-tick"))
}

// proofLaunch starts a core process on its own pool from url (Shutdown closes it).
func proofLaunch(t *testing.T, url string) *Flow {
	t.Helper()
	pool, err := pgxpool.New(context.Background(), url)
	if err != nil {
		t.Fatal(err)
	}
	cfg := town.Defaults()
	f, err := Launch(context.Background(), Options{ExecutorID: "core", Pool: pool, Listen: []string{QueueCore}, Town: &cfg, Register: proofRegister})
	if err != nil {
		t.Fatal(err)
	}
	return f
}

func proofUntil(t *testing.T, what string, ok func() bool) {
	t.Helper()
	for deadline := time.Now().Add(30 * time.Second); !ok(); time.Sleep(50 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
	}
}

func proofSteps(t *testing.T, c dbos.Context, id string) []string {
	t.Helper()
	steps, err := dbos.GetWorkflowSteps(c, id)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, s := range steps {
		names = append(names, fmt.Sprintf("%d:%s", s.StepID, s.StepName))
	}
	return names
}

// TestV2ProofWaitAndReply: points 1 and 2. A wait is readable from outside, survives a restart,
// wakes on its own message name, and a late reply to an answered wait is not read by the next.
func TestV2ProofWaitAndReply(t *testing.T) {
	_, url := storetest.New(t)
	look, err := pgxpool.New(context.Background(), url)
	if err != nil {
		t.Fatal(err)
	}
	defer look.Close()
	f := proofLaunch(t, url)
	const id = "work-1"
	if _, err := dbos.RunWorkflow(f.Ctx, proofAsker, "", dbos.WithWorkflowID(id)); err != nil {
		t.Fatal(err)
	}

	// (b) the question is readable from outside while the workflow waits
	q, err := dbos.GetEvent[string](f.Ctx, id, "question", 10*time.Second)
	if err != nil || q != "first question" {
		t.Fatalf("GetEvent question = %q, %v", q, err)
	}
	proofUntil(t, "the wait-1 Recv", func() bool {
		return strings.Contains(strings.Join(proofSteps(t, f.Ctx, id), " "), "DBOS.sleep")
	})
	// the inbox as a query: pending workflows whose attributes say they wait
	inbox, err := dbos.ListWorkflows(f.Ctx, dbos.WithFilterStatus(dbos.WorkflowStatusPending),
		dbos.WithFilterAttributes(map[string]any{"waiting": true}), dbos.WithFilterLoadInput(false), dbos.WithFilterLoadOutput(false))
	if err != nil || len(inbox) != 1 || inbox[0].ID != id || inbox[0].Attributes["wait"] != "wait-1" {
		t.Fatalf("inbox by attributes: %+v %v", inbox, err)
	}

	// point 2: what DBOS reports for a workflow blocked in Recv
	st, err := dbos.RetrieveWorkflow[[]string](f.Ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	status, err := st.GetStatus()
	if err != nil || status.Status != dbos.WorkflowStatusPending {
		t.Fatalf("status while waiting = %v %v", status.Status, err)
	}
	waitingSteps := proofSteps(t, f.Ctx, id)
	t.Logf("point 2: status while waiting in Recv = %s; steps = %v", status.Status, waitingSteps)
	// the only trace of the wait: Recv books its step id and the sleep's together and records the
	// sleep (its deadline) first, so a waiting workflow ends in DBOS.sleep with the id before it missing
	if strings.Join(waitingSteps, " ") != "0:DBOS.setEvent 1:DBOS.updateWorkflowAttributes 3:DBOS.sleep" {
		t.Fatalf("steps while waiting: %v", waitingSteps)
	}
	var notif int
	if err := look.QueryRow(context.Background(), `select count(*) from dbos.notifications where destination_uuid = $1`, id).Scan(&notif); err != nil {
		t.Fatal(err)
	}
	t.Logf("point 2: notifications rows for it while waiting = %d", notif)

	// (c) restart: a new DBOS process on the same database recovers the waiting workflow
	f.Shutdown()
	var after string
	look.QueryRow(context.Background(), `select status from dbos.workflow_status where workflow_uuid = $1`, id).Scan(&after)
	if after != "PENDING" {
		t.Fatalf("after shutdown: %s; want PENDING", after)
	}
	f = proofLaunch(t, url)
	defer f.Shutdown()
	if q, err := dbos.GetEvent[string](f.Ctx, id, "question", 10*time.Second); err != nil || q != "first question" {
		t.Fatalf("after restart GetEvent = %q, %v", q, err)
	}
	proofUntil(t, "the recovered workflow to wait again", func() bool {
		var n int
		look.QueryRow(context.Background(), `select recovery_attempts from dbos.workflow_status where workflow_uuid = $1`, id).Scan(&n)
		return n >= 2
	})

	// the reply wakes it; it asks the second question on wait-2
	if err := dbos.Send(f.Ctx, id, "answer one", "wait-1"); err != nil {
		t.Fatal(err)
	}
	proofUntil(t, "the second question", func() bool {
		q, _ := dbos.GetEvent[string](f.Ctx, id, "question", time.Second)
		return q == "second question"
	})
	proofUntil(t, "the wait-2 Recv", func() bool {
		return strings.Count(strings.Join(proofSteps(t, f.Ctx, id), " "), "DBOS.sleep") == 2
	})

	// (a) a late or duplicate reply to wait-1 is not read by the wait-2 Recv
	if err := dbos.Send(f.Ctx, id, "late answer one", "wait-1"); err != nil {
		t.Fatal(err)
	}
	time.Sleep(2 * time.Second)
	h, err := dbos.RetrieveWorkflow[[]string](f.Ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	if s, err := h.GetStatus(); err != nil || s.Status != dbos.WorkflowStatusPending {
		t.Fatalf("after a late wait-1 reply the workflow is %s (%v); want PENDING", s.Status, err)
	}
	if err := dbos.Send(f.Ctx, id, "answer two", "wait-2"); err != nil {
		t.Fatal(err)
	}
	got, err := h.GetResult(dbos.WithHandleTimeout(30 * time.Second))
	if err != nil || len(got) != 2 || got[0] != "answer one" || got[1] != "answer two" {
		t.Fatalf("replies = %v, %v; want [answer one answer two]", got, err)
	}
	var left string
	if err := look.QueryRow(context.Background(), `select string_agg(topic || '=' || consumed::text, ',' order by created_at_epoch_ms)
		from dbos.notifications where destination_uuid = $1`, id).Scan(&left); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(left, "wait-1=false") {
		t.Fatalf("the late reply should stay unconsumed: %s", left)
	}
	t.Logf("point 1: replies %v; notifications after finish: %s", got, left)
	t.Logf("point 1: steps of the finished asker: %v", proofSteps(t, f.Ctx, id))

	// point 6 for this workflow: DeleteWorkflows drops status, steps, events and its messages?
	if err := dbos.DeleteWorkflows(f.Ctx, []string{id}); err != nil {
		t.Fatal(err)
	}
	var ws, ops, evs, evh, nts int
	if err := look.QueryRow(context.Background(), `select (select count(*) from dbos.workflow_status where workflow_uuid = $1),
		(select count(*) from dbos.operation_outputs where workflow_uuid = $1),
		(select count(*) from dbos.workflow_events where workflow_uuid = $1),
		(select count(*) from dbos.workflow_events_history where workflow_uuid = $1),
		(select count(*) from dbos.notifications where destination_uuid = $1)`, id).Scan(&ws, &ops, &evs, &evh, &nts); err != nil {
		t.Fatal(err)
	}
	t.Logf("point 6: after DeleteWorkflows: status %d, operation_outputs %d, events %d, events_history %d, notifications %d", ws, ops, evs, evh, nts)
	if ws+ops+evs+evh != 0 {
		t.Fatalf("DeleteWorkflows left rows behind")
	}
}

// TestV2ProofChildrenStepsSchedules: points 3, 4, 5 and 6.
func TestV2ProofChildrenStepsSchedules(t *testing.T) {
	_, url := storetest.New(t)
	look, err := pgxpool.New(context.Background(), url)
	if err != nil {
		t.Fatal(err)
	}
	defer look.Close()
	f := proofLaunch(t, url)
	defer f.Shutdown()
	c := f.Ctx

	// ~2000 finished workflows of history
	start := time.Now()
	var wg sync.WaitGroup
	errs := make(chan error, 20)
	for w := range 20 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := range 100 {
				h, err := dbos.RunWorkflow(c, proofNoop, strings.Repeat("x", 2048), dbos.WithWorkflowID(fmt.Sprintf("old-%d-%d", w, i)))
				if err == nil {
					_, err = h.GetResult()
				}
				if err != nil {
					errs <- err
					return
				}
			}
		}()
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Fatal(err)
	}
	t.Logf("2000 finished workflows written in %v", time.Since(start).Round(time.Millisecond))

	// point 4, a step still running: proofSlow holds its "agent" step open
	if _, err := dbos.RunWorkflow(c, proofSlow, "", dbos.WithWorkflowID("slow-1")); err != nil {
		t.Fatal(err)
	}
	proofUntil(t, "slow-1's first step", func() bool { return len(proofSteps(t, c, "slow-1")) >= 1 })
	time.Sleep(500 * time.Millisecond)
	running, err := dbos.GetWorkflowSteps(c, "slow-1")
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("point 4: steps of slow-1 while its agent step runs: %v", proofSteps(t, c, "slow-1"))
	for _, s := range running {
		if s.StepName == "agent" {
			t.Fatalf("point 4: the running step is visible: started %v completed %v", s.StartedAt, s.CompletedAt)
		}
	}
	// what DBOS says about a workflow inside a long step, to compare with one inside Recv
	if st, err := dbos.ListWorkflows(c, dbos.WithFilterWorkflowIDs("slow-1")); err == nil && len(st) == 1 {
		t.Logf("point 2: status while running a step = %s", st[0].Status)
	}

	// point 3: children with their inputs, listed by parent
	payload := strings.Repeat("k", 4096)
	for _, n := range []int{5, 50} {
		pid := fmt.Sprintf("parent-%d", n)
		h, err := dbos.RunWorkflow(c, proofParent, proofIn{N: n, Payload: payload}, dbos.WithWorkflowID(pid))
		if err != nil {
			t.Fatal(err)
		}
		if got, err := h.GetResult(dbos.WithHandleTimeout(2 * time.Minute)); err != nil || got != n {
			t.Fatalf("%s = %d, %v", pid, got, err)
		}
		var best time.Duration
		var kids []dbos.WorkflowStatus
		for i := range 5 {
			t0 := time.Now()
			kids, err = dbos.ListWorkflows(c, dbos.WithFilterParentWorkflowID(pid), dbos.WithFilterLoadInput(true), dbos.WithFilterLoadOutput(true))
			if d := time.Since(t0); i == 0 || d < best {
				best = d
			}
			if err != nil {
				t.Fatal(err)
			}
		}
		if len(kids) != n {
			t.Fatalf("%s lists %d children; want %d", pid, len(kids), n)
		}
		for _, k := range kids {
			in := fmt.Sprint(k.Input)
			out, _ := k.Output.(string)
			if !strings.Contains(in, payload) || !strings.Contains(out, "4096 bytes") || k.ParentWorkflowID != pid {
				t.Fatalf("child %s: input %T (%d chars) output %q parent %q", k.ID, k.Input, len(in), out, k.ParentWorkflowID)
			}
		}
		t.Logf("point 3: N=%d: ListWorkflows(WithFilterParentWorkflowID, load input+output) best of 5 = %.2f ms; first child id %s, input %T",
			n, float64(best.Microseconds())/1000, kids[0].ID, kids[0].Input)
	}
	var total int
	if err := look.QueryRow(context.Background(), `select count(*) from dbos.workflow_status`).Scan(&total); err != nil {
		t.Fatal(err)
	}
	for _, load := range []bool{true, false} {
		var best time.Duration
		var pend []dbos.WorkflowStatus
		for i := range 5 {
			t0 := time.Now()
			pend, err = dbos.ListWorkflows(c, dbos.WithFilterStatus(dbos.WorkflowStatusPending), dbos.WithFilterLoadInput(load), dbos.WithFilterLoadOutput(load))
			if d := time.Since(t0); i == 0 || d < best {
				best = d
			}
			if err != nil {
				t.Fatal(err)
			}
		}
		t.Logf("point 3: ListWorkflows(PENDING, load=%v) over %d workflows: %d found, best of 5 = %.2f ms", load, total, len(pend), float64(best.Microseconds())/1000)
	}

	// point 4, a finished child
	kids, _ := dbos.ListWorkflows(c, dbos.WithFilterParentWorkflowID("parent-5"), dbos.WithFilterLoadInput(false))
	steps, err := dbos.GetWorkflowSteps(c, kids[0].ID)
	if err != nil || len(steps) != 2 {
		t.Fatalf("child steps: %+v %v", steps, err)
	}
	for _, s := range steps {
		t.Logf("point 4: finished child step %d %q output=%v (%T) error=%v started=%v completed=%v child=%q",
			s.StepID, s.StepName, s.Output, s.Output, s.Error, !s.StartedAt.IsZero(), !s.CompletedAt.IsZero(), s.ChildWorkflowID)
	}
	if steps[0].StepName != "read" || steps[0].Output == nil || steps[1].StepName != "fails" || steps[1].Error == nil {
		t.Fatalf("child steps not as recorded: %+v", steps)
	}
	parentSteps, _ := dbos.GetWorkflowSteps(c, "parent-5", dbos.WithStepsLoadOutput(false))
	t.Logf("point 4: parent-5 steps: %d, first %q child=%q", len(parentSteps), parentSteps[0].StepName, parentSteps[0].ChildWorkflowID)
	close(proofSlowGate)
	if h, err := dbos.RetrieveWorkflow[string](c, "slow-1"); err == nil {
		h.GetResult(dbos.WithHandleTimeout(10 * time.Second))
	}

	// point 5: schedules
	if err := dbos.ApplySchedules(c, []dbos.ScheduleSpec{{ScheduleName: "watch:disk", Schedule: "CRON_TZ=UTC 0 */5 * * * *",
		Workflow: proofTick, Context: map[string]string{"name": "disk"}, QueueName: QueueCore}}); err != nil {
		t.Fatal(err)
	}
	if err := dbos.PauseSchedule(c, "watch:disk"); err != nil {
		t.Fatal(err)
	}
	scheds, err := dbos.ListSchedules(c, dbos.WithScheduleNamePrefixes("watch:"))
	if err != nil || len(scheds) != 1 {
		t.Fatalf("ListSchedules: %+v %v", scheds, err)
	}
	s := scheds[0]
	t.Logf("point 5: ListSchedules -> name %q workflow %q schedule %q status %q context %s last_fired %v queue %q backfill %v tz %q",
		s.ScheduleName, s.WorkflowName, s.Schedule, s.Status, s.Context, s.LastFiredAt, s.QueueName, s.AutomaticBackfill, s.CronTimezone)
	if s.Status != dbos.ScheduleStatusPaused || !strings.Contains(string(s.Context), "disk") {
		t.Fatalf("schedule %+v", s)
	}

	// point 6: dropping a finished Work's history is one call with WithDeleteChildren
	var before int
	if err := look.QueryRow(context.Background(), `select count(*) from dbos.workflow_status where workflow_uuid = 'parent-50' or parent_workflow_id = 'parent-50'`).Scan(&before); err != nil || before != 51 {
		t.Fatalf("before delete: %d %v", before, err)
	}
	if err := dbos.DeleteWorkflows(c, []string{"parent-50"}, dbos.WithDeleteChildren()); err != nil {
		t.Fatal(err)
	}
	var rest, ops int
	if err := look.QueryRow(context.Background(), `select (select count(*) from dbos.workflow_status where workflow_uuid like 'parent-50%'),
		(select count(*) from dbos.operation_outputs where workflow_uuid like 'parent-50%')`).Scan(&rest, &ops); err != nil {
		t.Fatal(err)
	}
	t.Logf("point 6: DeleteWorkflows(parent-50, WithDeleteChildren) removed %d workflows; left %d status rows, %d step rows", before, rest, ops)
	if rest != 0 || ops != 0 {
		t.Fatalf("history left after delete")
	}
}
