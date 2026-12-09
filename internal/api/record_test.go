package api

import (
	"context"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/asitha-w/pw-town/internal/api/client"
	"github.com/asitha-w/pw-town/internal/flow"
)

// TestRecords: the Doctor's rounds are check and health records and the Health tab reads them back,
// the town's checks from the newest round that checked the town; a quiet tick leaves checks and no
// report; what a check saw is shown masked; an agent run's cost is a cost record that today's spend
// adds up, once per run.
func TestRecords(t *testing.T) {
	ctx := context.Background()
	pool := dbPool(t)
	_, ts := testServer(t, pool, routes)
	c := client.New(ts.URL, callerTokens[Session])
	tok := "ghp_" + strings.Repeat("a1B2", 9)
	report := func(cause string, failing int, lines ...client.Health) string {
		t.Helper()
		var out map[string]string
		if _, err := c.Do(ctx, http.MethodPost, "/v1/health", client.HealthReport{Cause: cause, State: "degraded", Checks: len(lines),
			Failing: failing, Lines: lines}, &out); err != nil {
			t.Fatal(err)
		}
		return out["id"]
	}
	first := report("start", 1, client.Health{Section: "town", Name: "docker", OK: true, Detail: "up"},
		client.Health{Section: "town", Name: "watch:gone", OK: false, Severity: "degraded", Detail: "boom"})
	if !strings.HasPrefix(first, "record-") {
		t.Fatalf("a report's id: %q", first)
	}
	time.Sleep(10 * time.Millisecond)
	report("hourly", 1, client.Health{Section: "town", Name: "docker", OK: false, Severity: "broken", Detail: "the daemon said " + tok, Fix: "! open -a Docker"})
	if id := report("watch:pods", 0, client.Health{Section: "town", Name: "docker", OK: true, Detail: "up again"}); id != "" {
		t.Fatalf("a quiet tick left report %s", id)
	}
	var page client.HealthPage
	if _, err := c.Do(ctx, http.MethodGet, "/v1/health", nil, &page); err != nil {
		t.Fatal(err)
	}
	if len(page.Town) != 1 || !page.Town[0].OK || page.Town[0].Detail != "up again" || page.Town[0].OkAt == nil || page.State != "healthy" {
		t.Fatalf("the town's checks: %+v (%s)", page.Town, page.State)
	}
	if len(page.Reports) != 2 || page.Reports[1].ID != first || page.Reports[0].Cause != "hourly" || len(page.Reports[0].Lines) != 1 {
		t.Fatalf("reports: %+v", page.Reports)
	}
	if d := page.Reports[0].Lines[0].Detail; strings.Contains(d, tok) || !strings.Contains(d, "[masked: looks like a token]") {
		t.Fatalf("a report's line shown as %q", d)
	}

	addTask(t, pool, "ik1.A.1", "step", time.Hour)
	for range 2 { // the runner may report a run's usage again: one record
		if _, err := client.New(ts.URL, callerTokens[Runner]).Do(ctx, http.MethodPost, "/v1/tasks/ik1.A.1/usage",
			Usage{Model: "sonnet", CostUSD: 0.5, TokensIn: 10, TokensOut: 5}, nil); err != nil {
			t.Fatal(err)
		}
	}
	var n int
	var spent float64
	pool.QueryRow(ctx, `select count(*), `+flow.Spent(flow.Today)+` from town.record where kind = 'cost' and run = 'ik1.A.1'`).Scan(&n, &spent)
	if n != 1 || spent != 0.5 {
		t.Fatalf("cost records %d, spent today $%.2f", n, spent)
	}
}

// TestRecordUpkeep: upkeep clears a body once its kind's body_days (town.enums) have passed and
// keeps it until then; a record past limits.record_days folds into its day's record, which keeps
// its kind among the labels and no body; the records left are those not yet due.
func TestRecordUpkeep(t *testing.T) {
	ctx := context.Background()
	pool := dbPool(t)
	for _, q := range []string{
		`insert into town.record (kind, name, at, run, labels, body) values
			('call', 'step', now() - interval '1 day', 'r1', '{"tool": "kubectl", "refused": "no"}', '{"stdout": "fresh"}'),
			('call', 'step', now() - interval '20 days', 'r2', '{"tool": "kubectl", "refused": "no"}', '{"stdout": "stale"}'),
			('health', 'hourly', now() - interval '20 days', null, '{"state": "healthy"}', '{"lines": []}'),
			('call', 'step', now() - interval '200 days', 'r3', '{"tool": "kubectl", "refused": "no"}', '{"stdout": "old"}'),
			('call', 'step', now() - interval '200 days', 'r4', '{"tool": "kubectl", "refused": "yes"}', '{"stdout": "old"}')`,
		`insert into town.record (kind, name, at, run, measures) values ('cost', 'worker', now() - interval '200 days', 'r5', '{"cost_usd": 2}')`,
	} {
		if _, err := pool.Exec(ctx, q); err != nil {
			t.Fatal(err)
		}
	}
	var gone, put, cleared int
	if err := pool.QueryRow(ctx, flow.RollUpSQL, 90, "upkeep-1").Scan(&gone, &put, &cleared); err != nil {
		t.Fatal(err)
	}
	if gone != 3 || put != 3 || cleared != 1 {
		t.Fatalf("%d records folded into %d day records, %d bodies cleared", gone, put, cleared)
	}
	var left, days string
	pool.QueryRow(ctx, `select string_agg(kind || ':' || coalesce(run, '-') || ':' || coalesce(body::text, 'null'), ' ' order by id) from town.record where kind <> 'day'`).Scan(&left)
	if left != `call:r1:{"stdout": "fresh"} call:r2:null health:-:{"lines": []}` {
		t.Fatalf("left: %s", left)
	}
	pool.QueryRow(ctx, `select string_agg(name || ':' || (labels->>'kind') || ':' || coalesce(labels->>'refused', '-') || ':' || (measures->>'n') ||
		':' || coalesce(measures->>'cost_usd', '-') || ':' || coalesce(body::text, 'null'), ' ' order by name, labels->>'refused') from town.record where kind = 'day'`).Scan(&days)
	if days != "step:call:no:1:-:null step:call:yes:1:-:null worker:cost:-:1:2:null" {
		t.Fatalf("day records: %s", days)
	}
}
