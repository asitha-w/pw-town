package know

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/asitha-w/pw-town/internal/store"
	"github.com/asitha-w/pw-town/internal/store/storetest"
)

func db(t *testing.T) *pgxpool.Pool {
	t.Helper()
	pool, _ := storetest.New(t)
	ctx := context.Background()
	if err := store.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	if err := LoadBuiltins(ctx, pool); err != nil {
		t.Fatal(err)
	}
	return pool
}

func TestBuiltinsLoadOnceAndPointAtEachOther(t *testing.T) {
	t.Parallel()
	pool := db(t)
	ctx := context.Background()
	if _, err := pool.Exec(ctx, `UPDATE knowledge.types SET version = 7 WHERE name = 'person'`); err != nil {
		t.Fatal(err)
	}
	if err := LoadBuiltins(ctx, pool); err != nil { // a restart leaves stored types alone
		t.Fatal(err)
	}
	stored := map[string]bool{}
	for _, name := range []string{"work", "system", "person", "playbook"} {
		ty, err := GetType(ctx, pool, name)
		if err != nil {
			t.Fatal(err)
		}
		stored[name] = true
		if name == "person" && ty.Version != 7 {
			t.Errorf("person version %d after a second load; want 7 (kept)", ty.Version)
		}
	}
	for _, name := range []string{"work", "system", "person", "playbook"} {
		ty, _ := GetType(ctx, pool, name)
		for rel, r := range ty.Relations {
			for _, to := range r.To {
				if !stored[to] {
					t.Errorf("%s %s points at %q, not a built-in type", name, rel, to)
				}
			}
		}
	}
}
