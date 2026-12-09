package store_test

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"testing"

	"github.com/jackc/pgx/v5/pgconn"

	"github.com/asitha-w/pw-town/internal/store"
	"github.com/asitha-w/pw-town/internal/store/storetest"
)

// town.held refuses a record of a kind enums does not hold, a definition of an unknown kind or
// state, and an id issued under a kind that is not one; a known kind passes. A def of each kind is
// accepted, and only a watch, a role and a job get an id.
func TestEnumsRefuseUnknownValue(t *testing.T) {
	t.Parallel()
	pool, _ := storetest.New(t)
	ctx := context.Background()
	if err := store.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `insert into town.record (kind, name) values ('call', 'session')`); err != nil {
		t.Fatalf("a known kind: %v", err)
	}
	for _, k := range []string{"watch", "role", "job", "setting", "runner"} {
		if _, err := pool.Exec(ctx, `insert into town.defs (kind, name, version, by) values ($1, 'a-' || $1, 1, 'test')`, k); err != nil {
			t.Fatalf("a def of kind %s: %v", k, err)
		}
	}
	var ids []string
	if err := pool.QueryRow(ctx, `select array_agg(value order by value) from town.enums where set = 'id' and ref like 'a-%'`).Scan(&ids); err != nil ||
		fmt.Sprint(ids) != "[job-1 role-1 watch-1]" {
		t.Fatalf("ids of defs: %v %v", ids, err)
	}
	for _, q := range []string{
		`insert into town.defs (kind, name, version, by) values ('gadget', 'x', 1, 'test')`,
		`insert into town.defs (kind, name, version, state, by) values ('watch', 'x', 1, 'live', 'test')`,
		`update town.defs set state = 'gone' where kind = 'setting'`,
		`insert into town.record (kind, name) values ('telemetry', 'x')`,
		`update town.record set kind = 'nonsense'`,
		`insert into town.enums (set, value, ref) values ('id', 'gadget-1', 'g-x')`,
		`select town.issue('gadget', 'g-x')`,
	} {
		var pe *pgconn.PgError
		if _, err := pool.Exec(ctx, q); !errors.As(err, &pe) || pe.Code != "23514" {
			t.Errorf("%s: %v, want a check violation", q, err)
		}
	}
}

// town.issue numbers each kind on its own and town.id_of resolves an id's thing; two issuers at
// once each get a number of their own; a definition keeps one id across its versions.
func TestEnumsIssueAndResolve(t *testing.T) {
	t.Parallel()
	pool, _ := storetest.New(t)
	ctx := context.Background()
	if err := store.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	var a, b, c string
	if err := pool.QueryRow(ctx, `select town.issue('run', 'work_a1.A.1'), town.issue('run', 'work_a1.B.1'), town.issue('watch', 'pods')`).Scan(&a, &b, &c); err != nil {
		t.Fatal(err)
	}
	if a != "run-1" || b != "run-2" || c != "watch-1" {
		t.Fatalf("issued %s %s %s", a, b, c)
	}
	var ref, id string
	if err := pool.QueryRow(ctx, `select ref, town.id_of('run', 'work_a1.B.1') from town.enums where set = 'id' and value = 'run-1'`).Scan(&ref, &id); err != nil || ref != "work_a1.A.1" || id != "run-2" {
		t.Fatalf("resolve: %q %q %v", ref, id, err)
	}
	const n = 40
	got := make(chan string, n)
	var wg sync.WaitGroup
	for i := range n {
		wg.Go(func() {
			var v string
			if err := pool.QueryRow(ctx, `select town.issue('item', $1)`, fmt.Sprint(i)).Scan(&v); err != nil {
				t.Error(err)
			}
			got <- v
		})
	}
	wg.Wait()
	close(got)
	seen := map[string]bool{}
	for v := range got {
		if seen[v] {
			t.Fatalf("%s issued twice", v)
		}
		seen[v] = true
	}
	if len(seen) != n || !seen["item-40"] {
		t.Fatalf("issued %d ids: %v", len(seen), seen)
	}
	// a start leaves the counters where they are
	if err := store.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	if err := pool.QueryRow(ctx, `select town.issue('run', 'work_a1.C.1')`).Scan(&a); err != nil || a != "run-3" {
		t.Fatalf("after a restart: %s %v", a, err)
	}
	for v := 1; v <= 2; v++ {
		if _, err := pool.Exec(ctx, `insert into town.defs (kind, name, version, state, by) values ('role', 'db', $1, 'proposed', 'test')`, v); err != nil {
			t.Fatal(err)
		}
	}
	var ids []string
	if err := pool.QueryRow(ctx, `select array_agg(value) from town.enums where set = 'id' and ref = 'db'`).Scan(&ids); err != nil || len(ids) != 1 || ids[0] != "role-1" {
		t.Fatalf("a role's ids: %v %v", ids, err)
	}
}
