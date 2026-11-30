package storetest_test

import (
	"context"
	"os"
	"os/exec"
	"strings"
	"testing"

	"github.com/asitha-w/pw-town/internal/store/storetest"
)

func TestVectorAndTrigram(t *testing.T) {
	t.Parallel()
	pool, _ := storetest.New(t)
	ctx := context.Background()
	_, err := pool.Exec(ctx, `
		CREATE TABLE things (id int PRIMARY KEY, title text, embedding vector(3));
		CREATE INDEX things_title_trgm ON things USING gin (title gin_trgm_ops);
		INSERT INTO things VALUES (1, 'crash loop in shop', '[1,0,0]'), (2, 'certificate expiry', '[0,1,0]');`)
	if err != nil {
		t.Fatal(err)
	}
	var id int
	if err := pool.QueryRow(ctx, `SELECT id FROM things ORDER BY embedding <-> '[0.9,0.1,0]' LIMIT 1`).Scan(&id); err != nil || id != 1 {
		t.Fatalf("nearest vector: id %d, err %v", id, err)
	}
	if err := pool.QueryRow(ctx, `SELECT id FROM things WHERE title % 'certficate expiry'`).Scan(&id); err != nil || id != 2 {
		t.Fatalf("trigram match: id %d, err %v", id, err)
	}
}

func TestParallelTestsGetTheirOwnDatabase(t *testing.T) {
	names := make(chan string, 2)
	for _, n := range []string{"a", "b"} {
		t.Run(n, func(t *testing.T) {
			t.Parallel()
			pool, _ := storetest.New(t)
			var db string
			if err := pool.QueryRow(context.Background(), "SELECT current_database()").Scan(&db); err != nil {
				t.Fatal(err)
			}
			names <- db
		})
	}
	t.Cleanup(func() {
		if len(names) < 2 {
			return // skipped: no database
		}
		a, b := <-names, <-names
		if a == b {
			t.Errorf("parallel tests shared a database: %q and %q", a, b)
		}
	})
}

// With PW_REQUIRE_DB=1 (or CI) a missing database fails the test instead of skipping it;
// without, it skips.
func TestMissingDatabaseFailsWhenRequired(t *testing.T) {
	if os.Getenv("PW_STORETEST_CHILD") == "1" {
		storetest.New(t)
		return
	}
	run := func(env ...string) (string, error) {
		cmd := exec.Command(os.Args[0], "-test.run=^TestMissingDatabaseFailsWhenRequired$", "-test.v")
		cmd.Env = append(os.Environ(), append([]string{"PW_STORETEST_CHILD=1", "PW_TEST_DATABASE_URL=", "CI="}, env...)...)
		out, err := cmd.CombinedOutput()
		return string(out), err
	}
	if out, err := run("PW_REQUIRE_DB=1"); err == nil || !strings.Contains(out, "must run") {
		t.Errorf("PW_REQUIRE_DB=1: %v\n%s", err, out)
	}
	if out, err := run("CI=true"); err == nil || !strings.Contains(out, "must run") {
		t.Errorf("CI=true: %v\n%s", err, out)
	}
	if out, err := run("PW_REQUIRE_DB="); err != nil || !strings.Contains(out, "SKIP") {
		t.Errorf("not required: %v\n%s", err, out)
	}
}
