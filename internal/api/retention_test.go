package api

import (
	"context"
	"testing"
	"time"

	"github.com/dbos-inc/dbos-transact-golang/dbos"

	"github.com/asitha-w/pw-town/internal/flow"
)

// Prune deletes a finished workflow older than the window with its children; a recent one and a
// running one stay.
func TestPrune(t *testing.T) {
	l := startLiveTown(t)
	ctx := context.Background()
	db := l.srv.Pool
	old := time.Now().Add(-20 * 24 * time.Hour).UnixMilli()
	if _, err := db.Exec(ctx, `insert into dbos.workflow_status (workflow_uuid, status, name, application_version, completed_at, parent_workflow_id) values
		('ikold', 'SUCCESS', '`+flow.WfWork+`', 'town-8', $1, null), ('ikold.A.1', 'SUCCESS', '`+flow.WfAgent+`', 'town-8', $1, 'ikold'),
		('iknew', 'SUCCESS', '`+flow.WfWork+`', 'town-8', $2, null), ('ikrun', 'PENDING', '`+flow.WfWork+`', 'town-8', null, null)`,
		old, time.Now().UnixMilli()); err != nil {
		t.Fatal(err)
	}
	if n, err := l.srv.Core.Prune(time.Now().Add(-14 * 24 * time.Hour)); err != nil || n != 1 {
		t.Fatalf("pruned %d: %v", n, err)
	}
	var left []string
	rows, _ := db.Query(ctx, `select workflow_uuid from dbos.workflow_status where workflow_uuid like 'ik%' order by 1`)
	for rows.Next() {
		var id string
		rows.Scan(&id)
		left = append(left, id)
	}
	if len(left) != 2 || left[0] != "iknew" || left[1] != "ikrun" {
		t.Fatalf("left %v", left)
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
