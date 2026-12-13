package flow

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/asitha-w/pw-town/internal/api/client"
	"github.com/asitha-w/pw-town/internal/know"
	"github.com/asitha-w/pw-town/internal/store"
	"github.com/asitha-w/pw-town/internal/store/storetest"
	"github.com/asitha-w/pw-town/internal/town"
)

// TestOneMissOneLevel: pw again on a Work that had ended well is one miss, at its time: the Work
// still counted when it ended, so finish drops to propose, not to look. A Work sent back while it
// was live is a miss then and never counts as good when it ends.
func TestOneMissOneLevel(t *testing.T) {
	pool, ctx := schema(t), context.Background()
	const pb = "playbook/stuck"
	if _, err := know.Create(ctx, pool, know.Human, client.KnowNew{Type: "playbook", Slug: "stuck", Title: "A stuck pod", State: "Restart it.",
		Fields: map[string]any{"goal": "it runs", "steps": []any{map[string]any{"id": "A", "task": "restart it"}}}}); err != nil {
		t.Fatal(err)
	}
	if err := know.Review(ctx, pool, pb, true); err != nil {
		t.Fatal(err)
	}
	cfg := town.Defaults()
	cfg.Levels.FinishAfter = 2
	v := know.PlaybookVersion("A stuck pod", "Restart it.", map[string]any{"goal": "it runs", "steps": []any{map[string]any{"id": "A", "task": "restart it"}}})
	at := time.Now().Add(-time.Hour)
	put := func(kind, name, work string, labels map[string]string) {
		at = at.Add(time.Minute)
		labels["playbook"], labels["version"] = pb, v
		if _, err := pool.Exec(ctx, `insert into town.record (at, kind, name, work, labels) values ($1, $2, $3, $4, $5)`, at, kind, name, work, labels); err != nil {
			t.Fatal(err)
		}
	}
	level := func(want string, good int) {
		t.Helper()
		lv, err := Standing(ctx, pool, &cfg, pb, "")
		if err != nil || lv.Level != want || lv.Good != good {
			t.Fatalf("want %s with %d good: %+v %v", want, good, lv, err)
		}
	}
	put(RecordWork, "k1", "w1", map[string]string{"outcome": "verified"})
	put(RecordWork, "k2", "w2", map[string]string{"outcome": "verified"})
	level("finish", 2)
	put(RecordControl, "again", "w1", map[string]string{"outcome": "done"})
	level("propose", 0)
	put(RecordControl, "again", "w3", map[string]string{"outcome": "done"})
	put(RecordWork, "k3", "w3", map[string]string{"outcome": "verified"})
	level("look", 0)
}

func schema(t *testing.T) *pgxpool.Pool {
	t.Helper()
	pool, _ := storetest.New(t)
	if err := store.Migrate(context.Background(), pool); err != nil {
		t.Fatal(err)
	}
	if err := know.LoadBuiltins(context.Background(), pool); err != nil {
		t.Fatal(err)
	}
	return pool
}
