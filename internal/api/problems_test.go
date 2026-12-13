package api

import (
	"context"
	"net/http"
	"testing"

	"github.com/asitha-w/pw-town/internal/flow"
	"github.com/asitha-w/pw-town/internal/town"
)

// TestProblems breaks one thing per core check and expects its row.
func TestProblems(t *testing.T) {
	l := startLiveTown(t)
	ctx := context.Background()
	ids := func() map[string]town.Problem {
		var is []town.Problem
		if _, err := l.session.Do(ctx, http.MethodGet, "/v1/problems", nil, &is); err != nil {
			t.Fatal(err)
		}
		m := map[string]town.Problem{}
		for _, i := range is {
			m[i.ID+" "+i.Subject] = i
		}
		return m
	}
	before := ids()
	if len(before) != 0 {
		t.Fatalf("a town with its runners up: %v", before)
	}
	l.srv.Town.Limits.TownDayUSD = 1
	for _, q := range []string{
		`insert into town.defs (kind, name, version, by) values ('setting', 'stopped', 1, 'session')`,
		`insert into town.defs (kind, name, version, state, live, by) values ('watch', 'w', 1, 'active', '{"failures": 3, "delay_s": 60}', 'session')`,
		`insert into town.record (kind, name, labels, body) values ('watch', 'w', '{"run": "tick", "outcome": "failed"}', '{"error": "boom"}')`,
		`insert into town.record (kind, name, run, labels, measures) values ('cost', 'worker', 't1', '{"model": "sonnet"}', '{"cost_usd": 1.5}')`,
		`insert into town.record (kind, name, run, labels) values ('unit', 'agent', 'work_x_1', '{"outcome": "failed", "reason": "claude-auth"}')`,
		`insert into town.record (kind, name, labels, body) values ('check', 'kube', '{"section": "connection", "ok": "no", "severity": "broken"}',
		   '{"detail": "error: You must be logged in to the server (Unauthorized)", "fix": "! pw connection login kube"}')`,
		`insert into dbos.workflow_status (workflow_uuid, status, name, queue_name)
		   values ('wf-unserved', 'ENQUEUED', '` + flow.WfAgent + `', 'agents:deep')`,
		`insert into dbos.workflow_status (workflow_uuid, status, name, queue_name, created_at)
		   select 'wf-q' || g, 'ENQUEUED', '` + flow.WfScript + `', 'watches', 0 from generate_series(1, 21) g`,
		`insert into dbos.workflow_status (workflow_uuid, status, name, workflow_deadline_epoch_ms)
		   values ('wf-stuck', 'PENDING', '` + flow.WfWork + `', 1000)`,
		`insert into town.work (id, key, title, source) values ('work_dead_1', 'dead', 'd', 'ask')`,
		`insert into dbos.workflow_status (workflow_uuid, status, name) values ('work_dead_1', 'MAX_RECOVERY_ATTEMPTS_EXCEEDED', '` + flow.WfWork + `')`,
	} {
		if _, err := l.srv.Pool.Exec(ctx, q); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	got := ids()
	for _, want := range []string{"town-stopped town", "watch-failing watch:w",
		"spend-over limits.town_day_usd", "claude-auth claude", "connection-failing connection:kube",
		"queue-unserved queue:agents:deep", "queue-backed-up queue:watches", "workflow-stuck workflow:wf-stuck", "work-dead work:work-1"} {
		if _, ok := got[want]; !ok {
			t.Errorf("missing %s", want)
		}
	}
	if i := got["connection-failing connection:kube"]; i.Class != "overseer" || i.Fix != "! pw connection login kube" {
		t.Errorf("connection row %+v", i)
	}
	// a broken problem is trouble: what needs you is only what waits on your answer, as pw now says
	if h, err := l.srv.Hall(ctx); err != nil || len(h.Inbox) != 0 || h.Town.NeedYou != 0 {
		t.Errorf("need you with an empty inbox and broken problems: %d %v", h.Town.NeedYou, err)
	}
	// a Work whose workflow DBOS will not resume is named, and pw end ends it
	if i, ok := got["work-dead work:work-1"]; !ok || i.Fix != "pw end work-1" {
		t.Errorf("dead Work: %+v %v", i, ok)
	}
	if err := post(ctx, l.session, "/v1/work/work-1/stop", map[string]string{}, nil); err != nil {
		t.Errorf("stop a Work past its recovery attempts: %v", err)
	}
	if _, ok := ids()["work-dead work:work-1"]; ok {
		t.Error("the dead Work is still reported after pw end")
	}
}
