package api

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/dbos-inc/dbos-transact-golang/dbos"

	"github.com/asitha-w/pw-town/internal/flow"
)

// Prune deletes a finished Work older than the window with its runs, its messages and events
// (DBOS's own cascade) and the readable ids of all of them; a recent one, a proposal's history and a
// running Work with an old finished run stay until they are due.
func TestPrune(t *testing.T) {
	l := startLiveTown(t)
	ctx := context.Background()
	db := l.srv.Pool
	old, now := time.Now().Add(-20*24*time.Hour).UnixMilli(), time.Now().UnixMilli()
	for _, q := range []string{`insert into dbos.workflow_status (workflow_uuid, status, name, application_version, completed_at, parent_workflow_id) values
		('work:old:1', 'SUCCESS', '` + flow.WfWork + `', 'town-8', $1, null), ('work:old:1.A.1', 'SUCCESS', '` + flow.WfAgent + `', 'town-8', $1, 'work:old:1'),
		('work:run:1', 'PENDING', '` + flow.WfWork + `', 'town-8', null, null), ('work:run:1.A.1', 'SUCCESS', '` + flow.WfAgent + `', 'town-8', $1, 'work:run:1'),
		('work:new:1', 'SUCCESS', '` + flow.WfWork + `', 'town-8', $2, null), ('proposal:job/x@1', 'SUCCESS', '` + flow.WfProposal + `', 'town-8', $1, null)`,
		`insert into dbos.notifications (destination_uuid, topic, message) values ('work:old:1', 'news', '{}')`,
		`insert into dbos.workflow_events (workflow_uuid, key, value) values ('work:old:1', 'wait', '{}')`,
		`insert into town.enums (set, value, ref) values ('id', 'work-900', 'work:old:1'), ('id', 'run-900', 'work:old:1.A.1'),
		('id', 'item-900', 'work:old:1'), ('id', 'work-901', 'work:run:1'), ('id', 'run-901', 'work:run:1.A.1'), ('id', 'work-902', 'work:new:1')`,
	} {
		if _, err := db.Exec(ctx, q, func() []any {
			if strings.HasPrefix(q, "insert into dbos.workflow_status") {
				return []any{old, now}
			}
			return nil
		}()...); err != nil {
			t.Fatal(err)
		}
	}
	left := func() string {
		var ids string
		db.QueryRow(ctx, `select concat_ws(' / ', (select string_agg(workflow_uuid, ' ' order by workflow_uuid) from dbos.workflow_status
			where workflow_uuid ~ '^(work|proposal):'), (select string_agg(value, ' ' order by value) from town.enums where set = 'id' and value ~ '-90'),
			(select count(*) from dbos.notifications) + (select count(*) from dbos.workflow_events where workflow_uuid = 'work:old:1'))`).Scan(&ids)
		return ids
	}
	if n, err := l.srv.Core.Prune(time.Now().Add(-14 * 24 * time.Hour)); err != nil || n != 2 {
		t.Fatalf("pruned %d: %v", n, err)
	}
	if got := left(); got != "work:new:1 work:run:1 work:run:1.A.1 / run-901 work-901 work-902 / 0" {
		t.Fatalf("left %s", got)
	}
	if _, err := db.Exec(ctx, `update dbos.workflow_status set status = 'SUCCESS', completed_at = $1 where workflow_uuid = 'work:run:1'`, old); err != nil {
		t.Fatal(err)
	}
	if n, err := l.srv.Core.Prune(time.Now().Add(-14 * 24 * time.Hour)); err != nil || n != 1 {
		t.Fatalf("pruned %d once all finished: %v", n, err)
	}
	if got := left(); got != "work:new:1 / work-902 / 0" {
		t.Fatalf("left %s once all finished", got)
	}
	// upkeep, as its schedule starts it: the prune, then the roll-up leaves an old record as its day's
	if _, err := db.Exec(ctx, `insert into town.record (kind, name, at, run, measures) values ('unit', 'agent', now() - interval '200 days', 'old', '{"cost_usd":1}')`); err != nil {
		t.Fatal(err)
	}
	h, err := dbos.TriggerSchedule[any](l.srv.Core.F.Ctx, flow.ScheduleUpkeep)
	if err == nil {
		_, err = h.GetResult()
	}
	var day, units int
	db.QueryRow(ctx, `select count(*) filter (where kind = 'day' and name = 'agent' and measures = '{"n": 1, "cost_usd": 1}'),
		count(*) filter (where kind = 'unit' and name in ('prune', 'rollup') and labels->>'workflow' = 'upkeep') from town.record`).Scan(&day, &units)
	if err != nil || day != 1 || units != 2 {
		t.Fatalf("upkeep: %d day records, %d unit records, %v", day, units, err)
	}
}
