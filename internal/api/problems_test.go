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
		`insert into town.tasks (id, kind, queue, token_hash, state, fail_reason, ended_at, expires_at)
		   values ('wk-1', 'step', 'agents', 'x', 'failed', 'claude-auth', now(), now())`,
		`insert into town.record (kind, name, labels, body) values ('check', 'kube', '{"section": "connection", "ok": "no", "severity": "broken"}',
		   '{"detail": "error: You must be logged in to the server (Unauthorized)", "fix": "! pw connection login kube"}')`,
		`insert into dbos.workflow_status (workflow_uuid, status, name, queue_name)
		   values ('wf-unserved', 'ENQUEUED', '` + flow.WfAgent + `', 'agents:deep')`,
		`insert into dbos.workflow_status (workflow_uuid, status, name, queue_name, created_at)
		   select 'wf-q' || g, 'ENQUEUED', '` + flow.WfScript + `', 'watches', 0 from generate_series(1, 21) g`,
		`insert into dbos.workflow_status (workflow_uuid, status, name, workflow_deadline_epoch_ms)
		   values ('wf-stuck', 'PENDING', '` + flow.WfWork + `', 1000)`,
		`insert into town.threads (id, key, title, source) values ('th-dead', 'dead', 'd', 'overseer')`,
		`insert into town.investigations (id, thread_id, started_by, goal) values ('ikdead1', 'th-dead', 'overseer', 'g')`,
		`insert into dbos.workflow_status (workflow_uuid, status, name) values ('ikdead1', 'MAX_RECOVERY_ATTEMPTS_EXCEEDED', '` + flow.WfWork + `')`,
	} {
		if _, err := l.srv.Pool.Exec(ctx, q); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	got := ids()
	for _, want := range []string{"town-stopped town", "watch-failing watch:w",
		"spend-over limits.town_day_usd", "claude-auth claude", "connection-failing connection:kube",
		"queue-unserved queue:agents:deep", "queue-backed-up queue:watches", "workflow-stuck workflow:wf-stuck"} {
		if _, ok := got[want]; !ok {
			t.Errorf("missing %s", want)
		}
	}
	if i := got["connection-failing connection:kube"]; i.Class != "overseer" || i.Fix != "! pw connection login kube" {
		t.Errorf("connection row %+v", i)
	}
	// W2: an investigation whose workflow DBOS will not resume is named, and asking again ends it.
	if i, ok := got["investigation-dead investigation:ikdead1"]; !ok || i.Fix != "pw thread reinvestigate th-dead" {
		t.Errorf("dead investigation: %+v %v", i, ok)
	}
	if err := post(ctx, l.session, "/v1/threads/th-dead/reinvestigate", map[string]string{}, nil); err != nil {
		t.Errorf("reinvestigate a Thread whose investigation is past its recovery attempts: %v", err)
	}
	if _, ok := ids()["investigation-dead investigation:ikdead1"]; ok {
		t.Error("the dead investigation is still reported after reinvestigate")
	}
}
