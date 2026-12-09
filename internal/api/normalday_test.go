package api

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/asitha-w/pw-town/internal/api/client"
	"github.com/asitha-w/pw-town/internal/flow"
)

// TestNormalDay: three watches tick at once, one of them with a burst of 20 findings, while the
// overseer asks three things. The burst is one flood Work, every finding with a responder is worked
// and answered, every ask is answered, the API answers meanwhile, and every id is issued once.
func TestNormalDay(t *testing.T) {
	l := startLiveTown(t)
	ctx, pool := context.Background(), l.srv.Pool
	scenes := map[string]*scene{"day": {}}
	fakeAgents(t, l, scenes)
	dir := t.TempDir()
	for _, w := range []struct {
		name string
		keys []string
	}{{"pods", nil}, {"disk", []string{"node-1"}}, {"certs", []string{"shop", "billing"}}} {
		keys := w.keys
		if w.name == "pods" {
			for i := range 20 {
				keys = append(keys, fmt.Sprint("crash-", i))
			}
		}
		var b strings.Builder
		for _, k := range keys {
			fmt.Fprintf(&b, `{"key": "%s/%s", "summary": "%s %s"}`+"\n", w.name, k, w.name, k)
		}
		out := filepath.Join(dir, w.name)
		os.WriteFile(out, []byte(b.String()), 0o644)
		addWatch(t, l, w.name, 1, "active", fmt.Sprintf("#!/bin/sh\n# pw-watch: %s\n# every: 1m\n# respond: [s:day] look at this finding\ncat %s\n", w.name, out))
	}
	var wg sync.WaitGroup
	for _, name := range []string{"pods", "disk", "certs"} {
		wg.Go(func() { tick(t, l, flowTick(name)) })
	}
	asks := make(chan string, 3)
	for i := range 3 {
		wg.Go(func() { id, _ := ask(t, l, fmt.Sprintf("[s:day] question %d", i)); asks <- id })
	}
	wg.Wait()
	close(asks)
	rows, _ := pool.Query(ctx, `select key, id from town.work`)
	works := map[string]string{}
	for rows.Next() {
		var k, id string
		rows.Scan(&k, &id)
		works[k] = id
	}
	rows.Close()
	if len(works) != 7 || works["pods/flood"] == "" {
		t.Fatalf("Works: %v", works) // the flood, node-1, two certs, three asks
	}
	start := time.Now()
	var w []client.Work
	if _, err := l.session.Do(ctx, "GET", "/v1/work", nil, &w); err != nil || time.Since(start) > 2*time.Second {
		t.Fatalf("the API while the Works run: %v after %s", err, time.Since(start))
	}
	for k, id := range works {
		if o := awaitWork(t, l, id); o.Outcome != "answered" {
			t.Fatalf("%s: %+v", k, o)
		}
	}
	var dup int
	pool.QueryRow(ctx, `select count(*) from (select ref from town.enums where set = 'id' and value ~ '^(work|run|item)-' group by ref, split_part(value, '-', 1) having count(*) > 1) d`).Scan(&dup)
	if dup != 0 {
		t.Fatalf("%d things got two ids", dup)
	}
}

// TestIssueUnderLoad: ids of every kind issued at once from many connections, as the core does (a
// Work's row and its id in one transaction behind its key's lock, a run's and an item's id each in
// its own statement, a definition's in its insert): nothing deadlocks and no id is issued twice.
func TestIssueUnderLoad(t *testing.T) {
	pool := dbPool(t)
	ctx := context.Background()
	var wg sync.WaitGroup
	errs := make(chan error, 400)
	for i := range 100 {
		wg.Go(func() {
			errs <- pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
				key := fmt.Sprint("w/", i%10, "/", i)
				if _, err := tx.Exec(ctx, `select pg_advisory_xact_lock(hashtext('work:' || $1))`, key); err != nil {
					return err
				}
				_, err := tx.Exec(ctx, `insert into town.work (id, key, title, source) values ($1, $2, 't', 'ask')`, fmt.Sprint("work_load_", i), key)
				return err
			})
		})
		wg.Go(func() {
			_, err := pool.Exec(ctx, `select coalesce(town.id_of('run', $1), town.issue('run', $1))`, fmt.Sprint("work_load_", i, ".A.1"))
			errs <- err
		})
		wg.Go(func() {
			_, err := pool.Exec(ctx, `select town.issue('item', $1)`, fmt.Sprint("work_load_", i))
			errs <- err
		})
		wg.Go(func() {
			_, err := pool.Exec(ctx, `insert into town.defs (kind, name, version, body, state, by) values ('watch', $1, 1, 'x', 'proposed', 'session')`, fmt.Sprint("w", i))
			errs <- err
		})
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatal(err)
		}
	}
	var ids, distinct int
	pool.QueryRow(ctx, `select count(*), count(distinct value) from town.enums where set = 'id' and value ~ '^(work|run|item|watch)-'`).Scan(&ids, &distinct)
	if ids != 400 || distinct != 400 {
		t.Fatalf("%d ids, %d distinct; want 400", ids, distinct)
	}
}

func flowTick(name string) flow.WatchTickIn { return flow.WatchTickIn{Name: name, Kind: "tick"} }
