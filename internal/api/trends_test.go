package api

import (
	"context"
	"fmt"
	"html"
	"net/http/httptest"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/asitha-w/pw-town/internal/api/client"
	"github.com/asitha-w/pw-town/internal/flow"
	"github.com/asitha-w/pw-town/internal/view"
)

var (
	trendTable = regexp.MustCompile(`(?s)<table class="watches" id="trend-([a-z-]+)">(.*?)</table>`)
	trendRow   = regexp.MustCompile(`(?s)<tr>(.*?)</tr>`)
	trendCellR = regexp.MustCompile(`(?s)<t[dh][^>]*>(.*?)</t[dh]>`)
)

// renderedTrends renders the Trends tab and reads its tables: figure -> "day|week from col" -> cell.
func renderedTrends(t *testing.T, s *Server) (map[string]map[string]string, string) {
	t.Helper()
	w := httptest.NewRecorder()
	view.New(s, "test").Handler().ServeHTTP(w, httptest.NewRequest("GET", "http://127.0.0.1/townhall/part/trends", nil))
	if w.Code != 200 {
		t.Fatalf("trends part: %d %s", w.Code, w.Body.String())
	}
	body := w.Body.String()
	out := map[string]map[string]string{}
	for _, tm := range trendTable.FindAllStringSubmatch(body, -1) {
		cells := map[string]string{}
		var by string
		var cols []string
		for _, rm := range trendRow.FindAllStringSubmatch(tm[2], -1) {
			var row []string
			for _, cm := range trendCellR.FindAllStringSubmatch(rm[1], -1) {
				row = append(row, html.UnescapeString(cm[1]))
			}
			switch row[0] {
			case "Day":
				by, cols = "day", row[1:]
			case "Week from":
				by, cols = "week", row[1:]
			default:
				for i, c := range row[1:] {
					cells[by+"|"+row[0]+"|"+cols[i]] = c
				}
			}
		}
		out[tm[1]] = cells
	}
	return out, body
}

// sameAsStatements: every figure the tab shows is its statement's rows, run on the table as the
// tab shows it, and "-" where the statement has no row.
func sameAsStatements(t *testing.T, s *Server, pool *pgxpool.Pool) map[string]map[string]string {
	t.Helper()
	ctx := context.Background()
	got, body := renderedTrends(t, s)
	tr, err := s.Trends(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != len(trends) || len(tr.Figures) != len(trends) {
		t.Fatalf("%d tables rendered, %d figures, want %d", len(got), len(tr.Figures), len(trends))
	}
	shown := regexp.MustCompile(`(?s)<pre>(.*?)</pre>`).FindAllStringSubmatch(body, -1)
	for i, f := range tr.Figures {
		if i >= len(shown) || html.UnescapeString(shown[i][1]) != f.SQL {
			t.Fatalf("%s: its statement is not shown under it", f.Key)
		}
		cells := got[f.Key]
		if len(cells) != (14+12)*len(f.Cols) {
			t.Fatalf("%s: %d cells, want %d", f.Key, len(cells), 26*len(f.Cols))
		}
		rows, err := pool.Query(ctx, f.SQL)
		if err != nil {
			t.Fatalf("%s: %v", f.Key, err)
		}
		seen := map[string]bool{}
		for rows.Next() {
			var by, grp string
			var at time.Time
			var v *float64
			if err := rows.Scan(&by, &at, &grp, &v); err != nil {
				t.Fatal(err)
			}
			col := grp
			if trends[i].grp == "''" {
				col = f.Cols[0]
			}
			k := by + "|" + at.UTC().Format(time.DateOnly) + "|" + col
			seen[k] = true
			if want := trendCell(trends[i].form, v); cells[k] != want {
				t.Fatalf("%s %s: the tab shows %q, its statement gives %q", f.Key, k, cells[k], want)
			}
		}
		if err := rows.Err(); err != nil {
			t.Fatal(err)
		}
		for k, c := range cells {
			if !seen[k] && c != "-" {
				t.Fatalf("%s %s: the tab shows %q where its statement has no row", f.Key, k, c)
			}
		}
	}
	return got
}

// TestTrends: on a town with known records, each figure on the Trends tab equals its statement, a
// few by value; upkeep's roll-up leaves the old records as day records and every figure unchanged.
// town.record has only the indexes its readers use: by kind and name (Trends, the schedules on Activity), by
// kind and time (upkeep, today's spend), by run (the trace, a run's cost and calls), by Thread (its cost) and
// by investigation (a cost record's, for the spend limits).
func TestTrends(t *testing.T) {
	ctx := context.Background()
	pool := dbPool(t)
	s := &Server{Pool: pool}
	var idx string
	if pool.QueryRow(ctx, `select string_agg(indexname, ' ' order by indexname) from pg_indexes where schemaname = 'town' and tablename = 'record'`).Scan(&idx); idx != "record_at record_by record_investigation record_pkey record_run record_work" {
		t.Fatalf("town.record's indexes: %s", idx)
	}
	add := func(kind, name, ago, labels, measures string) {
		t.Helper()
		if _, err := pool.Exec(ctx, `insert into town.record (kind, name, at, run, work, labels, measures)
			values ($1, $2, now() - $3::interval, 'wf-1', 'th-1', $4, $5)`, kind, name, ago, labels, measures); err != nil {
			t.Fatal(err)
		}
	}
	for _, ago := range []string{"1 minute", "3 days", "20 days", "50 days", "100 days"} {
		add("unit", "agent", ago, `{"workflow":"work","role":"worker","profile":"sre","outcome":"result","model":"m1","watch":"w1","runner":"r1","step":"s1"}`,
			`{"cost_usd":0.5,"ran_ms":2000,"waited_ms":500,"attempt":1,"round":0,"steps_from":3,"steps_to":5,"tool:Bash":3,"tool:Read":2}`)
		add("unit", "agent", ago, `{"workflow":"work","role":"worker","profile":"sre","outcome":"parked","model":"m1","runner":"r1"}`,
			`{"cost_usd":0.25,"ran_ms":1000,"waited_ms":100,"attempt":1}`)
		add("unit", "agent", ago, `{"workflow":"work","role":"mayor","profile":"mayor","outcome":"failed","reason":"deadline","model":"m2","runner":"r2"}`,
			`{"cost_usd":0.25,"ran_ms":9000,"waited_ms":0,"attempt":2,"round":1}`)
		add("unit", "answer", ago, `{"workflow":"work","outcome":"answered","by":"rule","playbook":"yes"}`, `{"round":0,"turns":1}`)
		add("unit", "answer", ago, `{"workflow":"work","outcome":"answered","by":"judge","playbook":"no"}`, `{"round":2,"turns":3}`)
		add("unit", "answer", ago, `{"workflow":"work","outcome":"unanswered","reason":"out of rounds","playbook":"no"}`, `{"round":3,"turns":4}`)
		add("unit", "ask", ago, `{"workflow":"work","ask":"question","outcome":"replied"}`, `{"waited_ms":60000}`)
		add("unit", "threads", ago, `{"workflow":"intake","run":"tick","outcome":"ok","watch":"w1"}`, `{"findings":3,"new":1,"refreshed":2}`)
		add("unit", "signal", ago, `{"workflow":"intake","signal":"ask","outcome":"started"}`, `{"investigations":1}`)
		add("unit", "script", ago, `{"workflow":"probe","run":"tick","outcome":"failed","runner":"r1","queue":"watches"}`, `{"waited_ms":100,"ran_ms":50}`)
		add("unit", "fire", ago, `{"workflow":"schedule","target":"probe","outcome":"started","watch":"w1"}`, `{"late_ms":120000}`)
		add("unit", "fire", ago, `{"workflow":"schedule","target":"job","job":"j1","outcome":"skipped"}`, `{"late_ms":10}`)
		add("control", "stop", ago, `{"target":"work","outcome":"done"}`, `{}`)
		add("call", "step", ago, `{"connection":"prod","tool":"kubectl","refused":"no"}`, `{}`)
		add("call", "session", ago, `{"connection":"prod","tool":"other","refused":"yes"}`, `{}`)
	}
	before := sameAsStatements(t, s, pool)
	if tr, err := s.Trends(ctx); err != nil || !slices.ContainsFunc(tr.Left, func(l client.TrendLeft) bool { return strings.Contains(l.Figure, "GitHub") }) {
		t.Fatalf("Not shown does not say a Thread holds no issue or pull request: %v", err)
	}
	today := "day|" + time.Now().UTC().Format(time.DateOnly) + "|"
	if time.Now().UTC().Hour() == 0 && time.Now().UTC().Minute() < 2 {
		t.Skip("a record of a minute ago may be yesterday's")
	}
	for fig, want := range map[string]map[string]string{
		"cost-answer": {"USD": "$0.50"}, "cost-model": {"m1": "$0.75", "m2": "$0.25"},
		"cost-profile": {"sre": "$0.75", "mayor": "$0.25"}, "cost-watch": {"w1": "$0.50", "no watch": "$0.50"}, "queue-wait": {"agent": "200ms", "script": "100ms"},
		"parked": {"parked": "1m0s"}, "found-watch": {"w1": "3"}, "opened-watch": {"w1": "1"}, "convert-watch": {"w1": "33%"},
		"calls-connection": {"prod": "2"}, "calls-tool": {"kubectl": "1", "other": "1"}, "refused-connection": {"prod": "1"}, "tools-tool": {"Bash": "3", "Read": "2"},
	} {
		for col, v := range want {
			if got := before[fig][today+col]; got != v {
				t.Fatalf("%s %s today: %q, want %q", fig, col, got, v)
			}
		}
	}

	var gone, put int
	if err := pool.QueryRow(ctx, flow.RollUpSQL, 1, "upkeep-1").Scan(&gone, &put, new(int)); err != nil {
		t.Fatal(err)
	}
	var raw, days int
	pool.QueryRow(ctx, `select count(*) filter (where kind <> 'day'), count(*) filter (where kind = 'day') from town.record`).Scan(&raw, &days)
	if gone != 4*15 || raw != 15 || put != days || days == 0 {
		t.Fatalf("roll-up: %d records gone, %d day records written; %d records and %d day records left", gone, put, raw, days)
	}
	after := sameAsStatements(t, s, pool)
	if fmt.Sprint(after) != fmt.Sprint(before) {
		for fig := range before {
			for k, v := range before[fig] {
				if after[fig][k] != v {
					t.Fatalf("%s %s: %q before the roll-up, %q after", fig, k, v, after[fig][k])
				}
			}
		}
	}
	// a second roll-up finds nothing to roll
	if err := pool.QueryRow(ctx, flow.RollUpSQL, 1, "upkeep-2").Scan(&gone, &put, new(int)); err != nil || gone != 0 || put != 0 {
		t.Fatalf("second roll-up: %d gone, %d written, %v", gone, put, err)
	}
}
