package know

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/asitha-w/pw-town/internal/api/client"
)

// The type is read inside the write's transaction: with one connection, a read through the pool
// would wait for the connection the transaction holds.
func TestWritesUseTheirTransaction(t *testing.T) {
	pool := db(t)
	cfg := pool.Config()
	cfg.MaxConns = 1
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	one, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer one.Close()
	for _, slug := range []string{"a", "b"} {
		if _, err := Create(ctx, one, Human, client.KnowNew{Type: "system", Slug: slug, Title: slug}); err != nil {
			t.Fatal(err)
		}
	}
	state := "fine"
	if _, err := Update(ctx, one, Human, "system/a", client.KnowPatch{State: &state}); err != nil {
		t.Fatalf("update: %v", err)
	}
	if _, err := AddEntry(ctx, one, Human, "system/a", client.KnowEntryIn{Section: "log", Text: "x"}); err != nil {
		t.Fatalf("entry: %v", err)
	}
	if _, err := Link(ctx, one, Human, client.KnowEdge{Src: "system/a", Rel: "depends_on", Dst: "system/b"}, true); err != nil {
		t.Fatalf("link: %v", err)
	}
}
