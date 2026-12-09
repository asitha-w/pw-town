package store_test

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"net/url"
	"os"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/asitha-w/pw-town/internal/store"
	"github.com/asitha-w/pw-town/internal/store/storetest"
)

var roleSeq atomic.Int64

func TestMigrateTwiceIsANoOp(t *testing.T) {
	t.Parallel()
	pool, _ := storetest.New(t)
	ctx := context.Background()
	var wg sync.WaitGroup
	errs := make(chan error, 2)
	for range 2 { // two cores starting together: the advisory lock makes one wait
		wg.Go(func() { errs <- store.Migrate(ctx, pool) })
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatal(err)
		}
	}
	before := snapshot(t, pool)
	if err := store.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	if after := snapshot(t, pool); after != before {
		t.Fatalf("second migrate changed the database:\nbefore %s\nafter  %s", before, after)
	}
	var tables int
	if err := pool.QueryRow(ctx, "SELECT count(*) FROM pg_tables WHERE schemaname = 'town'").Scan(&tables); err != nil || tables != 10 {
		t.Fatalf("town tables: %d, err %v; want the 10 of 0001_town.sql", tables, err)
	}
}

// snapshot is what a migration could change: the applied migrations and the town's relations.
func snapshot(t *testing.T, pool *pgxpool.Pool) string {
	t.Helper()
	var s string
	err := pool.QueryRow(context.Background(), `SELECT
		(SELECT string_agg(name || '@' || applied_at, ',' ORDER BY name) FROM public.schema_migrations) || ' / ' ||
		(SELECT string_agg(c.oid::text || ':' || relname, ',' ORDER BY c.oid) FROM pg_class c
		 JOIN pg_namespace n ON n.oid = relnamespace WHERE nspname = 'town')`).Scan(&s)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func TestRoles(t *testing.T) {
	t.Parallel()
	core, dbos := testRoles(t)
	admin, dbURL := storetest.New(t)
	ctx := context.Background()
	for range 2 { // the second run finds the roles and only resets their passwords
		if err := store.EnsureRoles(ctx, admin, core, dbos); err != nil {
			t.Fatal(err)
		}
	}

	corePool, err := store.Open(ctx, as(t, dbURL, core))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(corePool.Close)
	var owner string
	if err := corePool.QueryRow(ctx, "SELECT nspowner::regrole::text FROM pg_namespace WHERE nspname = 'town'").Scan(&owner); err != nil || owner != core.Name {
		t.Fatalf("town owner %q, err %v; want %q", owner, err, core.Name)
	}
	// What DBOS does at launch with the core's connection, then the core's grant, then a table
	// added by a later DBOS version.
	mustExec(t, corePool, "CREATE SCHEMA dbos; CREATE TABLE dbos.workflow_status (id text PRIMARY KEY)")
	if err := store.GrantDBOS(ctx, corePool, dbos.Name); err != nil {
		t.Fatal(err)
	}
	mustExec(t, corePool, "CREATE TABLE dbos.later (id text PRIMARY KEY)")

	dbosPool, err := pgxpool.New(ctx, as(t, dbURL, dbos))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(dbosPool.Close)
	for _, table := range []string{"town.threads", "town.inbox", "knowledge.types", "knowledge.nodes", "knowledge.entries", "knowledge.edges"} {
		_, err := dbosPool.Exec(ctx, "SELECT * FROM "+table)
		if pgErr := (*pgconn.PgError)(nil); !errors.As(err, &pgErr) || pgErr.Code != "42501" {
			t.Errorf("%s SELECT %s: err %v; want permission denied (42501)", dbos.Name, table, err)
		}
		mustExec(t, corePool, "SELECT * FROM "+table)
	}
	for _, table := range []string{"dbos.workflow_status", "dbos.later"} {
		mustExec(t, dbosPool, "INSERT INTO "+table+" VALUES ('wf-1'); SELECT * FROM "+table+"; DELETE FROM "+table)
	}
}

func TestInboxInsertNotifiesTownChanged(t *testing.T) {
	t.Parallel()
	pool, dbURL := storetest.New(t)
	ctx := context.Background()
	if err := store.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	listener, err := pgx.Connect(ctx, dbURL)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { listener.Close(context.Background()) })
	mustExec(t, listener, "LISTEN town_changed")
	for table, insert := range map[string]string{
		"inbox": `INSERT INTO town.inbox (id, wait_key, thread_id, kind, addressee, subject, title, author)
			VALUES ('rq-0a1b2c', 'ik00001:plan', 'th-health', 'direction', 'session', 'inv:ik00001', 'Plan needed for ik00001', 'core')`,
		"threads": `INSERT INTO town.threads (id, key, title, source, watch) VALUES ('th-0a1b2c', 'shop/web', 'crash loop', 'watch', 'pods')`,
		"defs":    `INSERT INTO town.defs (kind, name, version, doc, by) VALUES ('setting', 'stopped', 1, '{"all": false}', 'session')`,
		"record":  `INSERT INTO town.record (kind, name) VALUES ('check', 'docker')`,
	} {
		mustExec(t, pool, insert)
		wctx, cancel := context.WithTimeout(ctx, 5*time.Second)
		n, err := listener.WaitForNotification(wctx)
		cancel()
		if err != nil || n.Channel != "town_changed" || n.Payload != table {
			t.Fatalf("after insert into town.%s: notification %+v, err %v; want town_changed %q", table, n, err, table)
		}
	}
}

// testRoles names a core and a DBOS role for this test alone (roles are cluster-wide, and other
// tests and agents share the cluster) and drops them when the test ends. The cleanup is
// registered before storetest.New, so it runs after the test database, which the core role
// owns, is dropped.
func testRoles(t *testing.T) (core, dbos store.Role) {
	t.Helper()
	prefix := fmt.Sprintf("pwt_%d_%d_", os.Getpid(), roleSeq.Add(1))
	core = store.Role{Name: prefix + "core", Password: rand.Text()}
	dbos = store.Role{Name: prefix + "dbos", Password: rand.Text()}
	t.Cleanup(func() {
		admin := os.Getenv(storetest.EnvURL)
		if admin == "" {
			return
		}
		ctx := context.Background()
		c, err := pgx.Connect(ctx, admin)
		if err != nil {
			t.Errorf("drop roles: %v", err)
			return
		}
		defer c.Close(ctx)
		for _, r := range []store.Role{core, dbos} {
			if _, err := c.Exec(ctx, "DROP ROLE IF EXISTS "+pgx.Identifier{r.Name}.Sanitize()); err != nil {
				t.Errorf("drop role %s: %v", r.Name, err)
			}
		}
	})
	return core, dbos
}

// as is the database URL with the role's login in it.
func as(t *testing.T, dbURL string, r store.Role) string {
	t.Helper()
	u, err := url.Parse(dbURL)
	if err != nil {
		t.Fatal(err)
	}
	u.User = url.UserPassword(r.Name, r.Password)
	return u.String()
}

func mustExec(t *testing.T, db interface {
	Exec(context.Context, string, ...any) (pgconn.CommandTag, error)
}, sql string) {
	t.Helper()
	if _, err := db.Exec(context.Background(), sql); err != nil {
		t.Fatalf("%s: %v", sql, err)
	}
}
