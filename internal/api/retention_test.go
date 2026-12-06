package api

import (
	"context"
	"testing"
	"time"

	"github.com/dbos-inc/dbos-transact-golang/dbos"

	"github.com/asitha-w/pw-town/internal/flow"
)

// Prune deletes a finished workflow older than the window with its children; a recent one and a
// running one stay. Work is a child of intake and a later look a delayed child of an ended work,
// so an old finished root with a pending child, or a delayed grandchild, is kept whole until its
// descendants have finished.
func TestPrune(t *testing.T) {
	l := startLiveTown(t)
	ctx := context.Background()
	db := l.srv.Pool
	old := time.Now().Add(-20 * 24 * time.Hour).UnixMilli()
	if _, err := db.Exec(ctx, `insert into dbos.workflow_status (workflow_uuid, status, name, application_version, completed_at, parent_workflow_id) values
		('in-old', 'SUCCESS', '`+flow.WfIntake+`', 'town-8', $1, null), ('ikold', 'SUCCESS', '`+flow.WfWork+`', 'town-8', $1, 'in-old'),
		('ikold.A.1', 'SUCCESS', '`+flow.WfAgent+`', 'town-8', $1, 'ikold'),
		('in-run', 'SUCCESS', '`+flow.WfIntake+`', 'town-8', $1, null), ('ikrun', 'PENDING', '`+flow.WfWork+`', 'town-8', null, 'in-run'),
		('in-end', 'SUCCESS', '`+flow.WfIntake+`', 'town-8', $1, null), ('ikend', 'SUCCESS', '`+flow.WfWork+`', 'town-8', $1, 'in-end'),
		('ikend.later', 'DELAYED', '`+flow.WfIntake+`', 'town-8', null, 'ikend'),
		('in-new', 'SUCCESS', '`+flow.WfIntake+`', 'town-8', $2, null), ('iknew', 'SUCCESS', '`+flow.WfWork+`', 'town-8', $2, 'in-new')`,
		old, time.Now().UnixMilli()); err != nil {
		t.Fatal(err)
	}
	left := func() string {
		var ids string
		db.QueryRow(ctx, `select string_agg(workflow_uuid, ' ' order by workflow_uuid) from dbos.workflow_status where workflow_uuid ~ '^i[kn]'`).Scan(&ids)
		return ids
	}
	if n, err := l.srv.Core.Prune(time.Now().Add(-14 * 24 * time.Hour)); err != nil || n != 1 {
		t.Fatalf("pruned %d: %v", n, err)
	}
	if got := left(); got != "ikend ikend.later iknew ikrun in-end in-new in-run" {
		t.Fatalf("left %s", got)
	}
	if _, err := db.Exec(ctx, `update dbos.workflow_status set status = 'SUCCESS', completed_at = $1 where workflow_uuid in ('ikrun', 'ikend.later')`,
		time.Now().UnixMilli()); err != nil {
		t.Fatal(err)
	}
	if n, err := l.srv.Core.Prune(time.Now().Add(-14 * 24 * time.Hour)); err != nil || n != 2 {
		t.Fatalf("pruned %d once all finished: %v", n, err)
	}
	if got := left(); got != "iknew in-new" {
		t.Fatalf("left %s once all finished", got)
	}
	// upkeep, as its schedule starts it: the prune, then the roll-up leaves an old record as its day's
	if _, err := db.Exec(ctx, `insert into town.telemetry (kind, name, at, run, measures) values ('unit', 'agent', now() - interval '200 days', 'old', '{"cost_usd":1}')`); err != nil {
		t.Fatal(err)
	}
	h, err := dbos.TriggerSchedule[any](l.srv.Core.F.Ctx, flow.ScheduleUpkeep)
	if err == nil {
		_, err = h.GetResult()
	}
	var day, units int
	db.QueryRow(ctx, `select count(*) filter (where kind = 'day' and name = 'agent' and measures = '{"n": 1, "cost_usd": 1}'),
		count(*) filter (where kind = 'unit' and name in ('prune', 'rollup') and labels->>'workflow' = 'upkeep') from town.telemetry`).Scan(&day, &units)
	if err != nil || day != 1 || units != 2 {
		t.Fatalf("upkeep: %d day records, %d unit records, %v", day, units, err)
	}
}
