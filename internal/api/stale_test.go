package api

import (
	"context"
	"testing"

	"github.com/asitha-w/pw-town/internal/flow"
)

// An investigation left unfinished by an older version is ended and its workflows cancelled, its
// Thread freed; a workflow of this version is left alone.
func TestSweepStale(t *testing.T) {
	l := startLiveTown(t)
	ctx := context.Background()
	db := l.srv.Pool
	for _, q := range []string{
		`insert into town.threads (id, key, title, source) values ('th-stale', 'shop/stale', 'stale', 'overseer')`,
		`insert into town.investigations (id, thread_id, started_by, goal) values ('ikold01', 'th-stale', 'overseer', 'g')`,
		`insert into town.tasks (id, kind, investigation, queue, token_hash, expires_at) values ('ikold01.A.1', 'step', 'ikold01', 'agents', '', now() + interval '1 hour')`,
		`insert into dbos.workflow_status (workflow_uuid, status, name, application_version, queue_name, executor_id) values
			('ikold01', 'PENDING', '` + flow.WfWork + `', 'town-7', 'core', 'core'),
			('ikold01.A.1', 'ENQUEUED', '` + flow.WfAgent + `', 'town-7', 'agents', 'runner-gone'),
			('iknow01', 'PENDING', '` + flow.WfWork + `', 'town-8', 'core', 'elsewhere')`,
		`update dbos.workflow_status set parent_workflow_id = 'ikold01' where workflow_uuid = 'ikold01.A.1'`,
	} {
		if _, err := db.Exec(ctx, q); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	n, err := sweepStale(ctx, db, l.srv.Core.F.Ctx)
	if err != nil || n != 2 {
		t.Fatalf("swept %d: %v", n, err)
	}
	var outcome, reason, task string
	if err := db.QueryRow(ctx, `select i.outcome, i.stop_reason, t.state from town.investigations i join town.tasks t on t.investigation = i.id
		where i.id = 'ikold01'`).Scan(&outcome, &reason, &task); err != nil || outcome != "stopped" || reason != "stale-version" || task != "failed" {
		t.Fatalf("investigation %s/%s, task %s: %v", outcome, reason, task, err)
	}
	for id, want := range map[string]string{"ikold01": "CANCELLED", "ikold01.A.1": "CANCELLED", "iknow01": "PENDING"} {
		var st string
		if err := db.QueryRow(ctx, `select status from dbos.workflow_status where workflow_uuid = $1`, id).Scan(&st); err != nil || st != want {
			t.Errorf("%s is %s, want %s: %v", id, st, want, err)
		}
	}
	if n, err := sweepStale(ctx, db, l.srv.Core.F.Ctx); err != nil || n != 0 {
		t.Fatalf("a second sweep cancelled %d: %v", n, err)
	}
	// the Town Hall's reads of the same rows through DBOS's aggregates
	if n, err := stepsQueued(l.srv.Core.F.Ctx); err != nil || n != 0 {
		t.Errorf("steps queued %d: %v", n, err)
	}
	if q, err := queueLoads(l.srv.Core.F.Ctx); err != nil || len(q) != 1 || q[0].Name != "core" || q[0].Running != 1 {
		t.Errorf("queues %+v: %v", q, err)
	}
}
