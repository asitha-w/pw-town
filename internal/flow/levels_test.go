package flow

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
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

// TestCameBackNeedsTheSameDetails: a watch's finding back after its Work ended verified is a
// came-back miss only when it is back with the details that Work fixed; the same key with other
// details is a new breakage, a Work of its own and no miss.
func TestCameBackNeedsTheSameDetails(t *testing.T) {
	pool, ctx := schema(t), context.Background()
	cfg := town.Defaults()
	c := &Core{Pool: pool, Town: &cfg}
	if _, err := pool.Exec(ctx, `insert into town.record (kind, name, work, labels) values ($1, 'deploy/web', 'w1',
		'{"outcome": "verified", "playbook": "playbook/p", "version": "v1", "hash": "aaaa"}')`, RecordWork); err != nil {
		t.Fatal(err)
	}
	misses := func(hash string) int {
		t.Helper()
		in := WorkIn{Key: "deploy/web", Source: SourceWatch, Hash: hash}
		if err := pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error { _, err := c.cameBack(ctx, tx, "w-"+hash, &in); return err }); err != nil {
			t.Fatal(err)
		}
		var n int
		pool.QueryRow(ctx, `select count(*) from town.record where kind = $1 and name = 'came-back' and labels->>'version' = 'v1'`, RecordMiss).Scan(&n)
		return n
	}
	if n := misses("bbbb"); n != 0 {
		t.Fatalf("the same key with other details counted %d came-back misses", n)
	}
	if n := misses("aaaa"); n != 1 {
		t.Fatalf("the same details back after a verified end: %d came-back misses, want 1", n)
	}
}

// TestPlaybookMatchStrength: a playbook found by words is the Work's job only when its when names
// the watch of the finding or all its words are in the goal; a goal that shares a word is help.
func TestPlaybookMatchStrength(t *testing.T) {
	pool, ctx := schema(t), context.Background()
	c := &Core{Pool: pool}
	if _, err := know.Create(ctx, pool, know.Human, client.KnowNew{Type: "playbook", Slug: "bad-tag", Title: "A deployment runs a tag that does not exist",
		State: "Point it at the last tag that exists.", Fields: map[string]any{"when": "the image-tags watch reports a missing image tag",
			"steps": []any{map[string]any{"id": "A", "task": "find the last tag"}}}}); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ goal, watch, why string }{
		{"deployment web is scaled to zero", "replicas", "not every word of its when is in the goal, and it does not name the watch replicas)"},
		{"deployment web is scaled to zero", "", "not every word of its when is in the goal)"},
		{"deployment web: image tag v9 is missing", "image-tags", ""},
		{"the image-tags watch reports a missing image tag on web", "", ""},
	} {
		_, book, why, err := c.bestPlaybook(ctx, tc.goal, tc.watch)
		if err != nil || book.ID != "playbook/bad-tag" || tc.why == "" && why != "" || tc.why != "" && !strings.HasSuffix(why, tc.why) {
			t.Errorf("%q from %q: %+v %q %v", tc.goal, tc.watch, book, why, err)
		}
	}
}
