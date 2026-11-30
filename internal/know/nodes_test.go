package know

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/asitha-w/pw-town/internal/api/client"
)

func mk(t *testing.T, pool *pgxpool.Pool, writer, typ, slug string, fields map[string]any) *client.KnowNode {
	t.Helper()
	n, err := Create(context.Background(), pool, writer, client.KnowNew{Type: typ, Slug: slug, Title: slug, Fields: fields})
	if err != nil {
		t.Fatalf("create %s/%s: %v", typ, slug, err)
	}
	return n
}

func version(t *testing.T, pool *pgxpool.Pool, id string) int {
	t.Helper()
	n, err := Get(context.Background(), pool, id)
	if err != nil {
		t.Fatal(err)
	}
	return n.Version
}

func TestCreateChecksSlugTypeFieldsAndExisting(t *testing.T) {
	t.Parallel()
	pool, ctx := db(t), context.Background()
	mk(t, pool, Human, "work", "platform-431", map[string]any{"stage": "active"})
	for name, c := range map[string]struct {
		in   client.KnowNew
		want error
	}{
		"existing":     {client.KnowNew{Type: "work", Slug: "platform-431", Title: "x", Fields: map[string]any{"stage": "active"}}, ErrConflict},
		"bad slug":     {client.KnowNew{Type: "work", Slug: "Bad_Slug", Title: "x"}, ErrInvalid},
		"no type":      {client.KnowNew{Type: "ticket", Slug: "a", Title: "x"}, ErrUndeclared},
		"no stage":     {client.KnowNew{Type: "work", Slug: "a", Title: "x"}, ErrInvalid},
		"bad stage":    {client.KnowNew{Type: "work", Slug: "a", Title: "x", Fields: map[string]any{"stage": "doing"}}, ErrInvalid},
		"edge field":   {client.KnowNew{Type: "work", Slug: "a", Title: "x", Fields: map[string]any{"stage": "active", "systems": []any{"shop"}}}, ErrUndeclared},
		"human gh_*":   {client.KnowNew{Type: "work", Slug: "a", Title: "x", Fields: map[string]any{"stage": "active", "gh_state": "open"}}, ErrNotOwner},
		"priority > 9": {client.KnowNew{Type: "work", Slug: "a", Title: "x", Fields: map[string]any{"stage": "active", "priority": 12}}, ErrInvalid},
	} {
		if _, err := Create(ctx, pool, Human, c.in); !errors.Is(err, c.want) {
			t.Errorf("%s: %v; want %v", name, err, c.want)
		}
	}
}

// A replayed entry is a no-op: one row, one version bump, the stored entry comes back.
func TestReplayedEntryIsNoop(t *testing.T) {
	t.Parallel()
	pool, ctx := db(t), context.Background()
	mk(t, pool, Human, "work", "platform-408", map[string]any{"stage": "active"})
	in := client.KnowEntryIn{Section: "log", Text: "step 2 done", Key: "ik1a2b3.v1.2.1"}
	first, err := AddEntry(ctx, pool, "producer:investigation", "408", in)
	if err != nil || first.Replayed || first.Node != "work/platform-408" {
		t.Fatalf("first: %+v %v", first, err)
	}
	in.Text = "a different text under the same key"
	again, err := AddEntry(ctx, pool, "producer:investigation", "work/platform-408", in)
	if err != nil || !again.Replayed || again.ID != first.ID || again.Text != "step 2 done" {
		t.Fatalf("replay: %+v %v; want the stored entry, replayed", again, err)
	}
	if es, _ := Entries(ctx, pool, "408", "", 0); len(es) != 1 {
		t.Errorf("%d entries after a replay; want 1", len(es))
	}
	if v := version(t, pool, "408"); v != 2 {
		t.Errorf("version %d; want 2 (created, one entry)", v)
	}
	if _, err := AddEntry(ctx, pool, "producer:trail", "408", client.KnowEntryIn{Section: "decision", Text: "x"}); !errors.Is(err, ErrNotOwner) {
		t.Errorf("a producer's decision: %v; want refused", err)
	}
	if _, err := AddEntry(ctx, pool, Human, "408", client.KnowEntryIn{Section: "context", Text: "x"}); !errors.Is(err, ErrInvalid) {
		t.Errorf("context without a ref: %v; want refused", err)
	}
}

func TestStaleVersionIsConflict(t *testing.T) {
	t.Parallel()
	pool, ctx := db(t), context.Background()
	n := mk(t, pool, Human, "work", "a", map[string]any{"stage": "active"})
	s := "waits on review"
	if _, err := Update(ctx, pool, Human, n.ID, client.KnowPatch{State: &s, Version: n.Version}); err != nil {
		t.Fatal(err)
	}
	_, err := Update(ctx, pool, Human, n.ID, client.KnowPatch{State: &s, Version: n.Version})
	if !errors.Is(err, ErrConflict) || !strings.Contains(err.Error(), "version 2, you read 1") {
		t.Fatalf("stale write: %v; want a conflict naming both versions", err)
	}
	long := strings.Repeat("x", 301)
	if _, err := Update(ctx, pool, Human, n.ID, client.KnowPatch{State: &long}); !errors.Is(err, ErrInvalid) {
		t.Errorf("a 301-character state: %v; want refused", err)
	}
}

// Ownership that depends on values, enforced on the write path, not in Check.
func TestValueRules(t *testing.T) {
	t.Parallel()
	pool, ctx := db(t), context.Background()
	sweep := "producer:github-sweep"
	mk(t, pool, "producer:inventory", "system", "shop", map[string]any{"kind": "namespace"}) // a producer titles what it creates
	n := mk(t, pool, Human, "work", "gh-12", map[string]any{"stage": "active", "priority_by": "sweep"})
	if _, err := Update(ctx, pool, sweep, n.ID, client.KnowPatch{Fields: map[string]any{"priority": 3, "gh_state": "open"}}); err != nil {
		t.Fatalf("sweep re-prioritising its own priority: %v", err)
	}
	got, err := Update(ctx, pool, Human, n.ID, client.KnowPatch{Fields: map[string]any{"priority": 1}})
	if err != nil || got.Fields["priority_by"] != Human {
		t.Fatalf("human priority: %v %v; want priority_by human", got.Fields, err)
	}
	for _, f := range []map[string]any{{"priority": 5}, {"priority_by": "sweep"}} {
		if _, err := Update(ctx, pool, sweep, n.ID, client.KnowPatch{Fields: f}); !errors.Is(err, ErrNotOwner) || !strings.Contains(err.Error(), "priority_by is human") {
			t.Errorf("sweep writing %v over a human priority: %v; want refused", f, err)
		}
	}
	title := "renamed"
	if _, err := Update(ctx, pool, sweep, n.ID, client.KnowPatch{Title: &title}); !errors.Is(err, ErrNotOwner) || !strings.Contains(err.Error(), "only when it creates") {
		t.Errorf("a producer changing a title: %v; want refused", err)
	}
	if _, err := Update(ctx, pool, Human, n.ID, client.KnowPatch{Title: &title, Fields: map[string]any{"gh_state": nil}}); !errors.Is(err, ErrNotOwner) {
		t.Errorf("human removing gh_state: %v; want refused", err)
	}
	got, err = Update(ctx, pool, Human, n.ID, client.KnowPatch{Title: &title, Fields: map[string]any{"priority": nil}})
	if _, has := got.Fields["priority"]; err != nil || has || got.Title != title || got.UpdatedBy != Human {
		t.Errorf("human title and removing priority: %+v %v", got, err)
	}
}

// link twice is a no-op; unlink twice too; each change bumps the source's version once.
func TestLinkTwiceIsNoop(t *testing.T) {
	t.Parallel()
	pool, ctx := db(t), context.Background()
	mk(t, pool, Human, "work", "a", map[string]any{"stage": "active"})
	mk(t, pool, Human, "system", "shop", nil)
	e := client.KnowEdge{Src: "work/a", Rel: "concerns", Dst: "shop"}
	for i, add := range []bool{true, true, false, false} {
		out, err := Link(ctx, pool, Human, e, add)
		if err != nil || out.Changed != (i%2 == 0) || out.Dst != "system/shop" {
			t.Fatalf("call %d (add %v): %+v %v", i, add, out, err)
		}
	}
	if v := version(t, pool, "work/a"); v != 3 {
		t.Errorf("version %d; want 3 (created, linked, unlinked)", v)
	}
	if _, err := Link(ctx, pool, Human, client.KnowEdge{Src: "work/a", Rel: "part_of", Dst: "shop"}, true); !errors.Is(err, ErrUndeclared) {
		t.Errorf("undeclared relation: %v", err)
	}
	if _, err := Link(ctx, pool, Human, client.KnowEdge{Src: "work/a", Rel: "blocked_by", Dst: "a"}, true); !errors.Is(err, ErrInvalid) {
		t.Errorf("a node blocked on itself: %v", err)
	}
	// a cycle through others is refused too (Cairn's block)
	mk(t, pool, Human, "work", "b", map[string]any{"stage": "active"})
	mk(t, pool, Human, "work", "c", map[string]any{"stage": "active"})
	for _, e := range [][2]string{{"work/a", "work/b"}, {"work/b", "work/c"}} {
		if _, err := Link(ctx, pool, Human, client.KnowEdge{Src: e[0], Rel: "blocked_by", Dst: e[1]}, true); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := Link(ctx, pool, Human, client.KnowEdge{Src: "work/c", Rel: "blocked_by", Dst: "work/a"}, true); !errors.Is(err, ErrInvalid) || !strings.Contains(err.Error(), "cycle") {
		t.Errorf("c blocked on a while a waits on c through b: %v; want a cycle refused", err)
	}
}

func TestShortIDs(t *testing.T) {
	t.Parallel()
	pool, ctx := db(t), context.Background()
	mk(t, pool, Human, "work", "platform-431", map[string]any{"stage": "active"})
	mk(t, pool, Human, "work", "shop-77", map[string]any{"stage": "active"})
	mk(t, pool, Human, "work", "web-77", map[string]any{"stage": "active"})
	if id, err := Resolve(ctx, pool, "431"); err != nil || id != "work/platform-431" {
		t.Errorf("431: %q %v", id, err)
	}
	if _, err := Resolve(ctx, pool, "77"); !errors.Is(err, ErrInvalid) || !strings.Contains(err.Error(), "work/shop-77, work/web-77") {
		t.Errorf("77 (two matches): %v", err)
	}
	if _, err := Get(ctx, pool, "999"); !errors.Is(err, ErrNotFound) {
		t.Errorf("999: %v", err)
	}
}

// describe of a busy node stays under the cap, escapes what writers wrote and labels each line.
func TestDescribeBusyNodeStaysUnderCap(t *testing.T) {
	t.Parallel()
	pool, ctx := db(t), context.Background()
	mk(t, pool, Human, "work", "busy", map[string]any{"stage": "active", "priority": 2, "tags": []any{"a", "b"}})
	long := strings.Repeat("word ", 80)
	for i := range 30 {
		mk(t, pool, Human, "system", fmt.Sprintf("sys-%02d-%s", i, strings.Repeat("x", 30)), nil)
		if _, err := Link(ctx, pool, Human, client.KnowEdge{Src: "busy", Rel: "concerns", Dst: fmt.Sprintf("system/sys-%02d-%s", i, strings.Repeat("x", 30))}, true); err != nil {
			t.Fatal(err)
		}
		for _, sec := range []string{"decision", "context", "log"} {
			if _, err := AddEntry(ctx, pool, Human, "busy", client.KnowEntryIn{Section: sec, Text: fmt.Sprintf("%d \x1b[31m%s", i, long), Ref: "docs/x.md"}); err != nil {
				t.Fatal(err)
			}
		}
	}
	d, err := Describe(ctx, pool, "busy")
	if err != nil {
		t.Fatal(err)
	}
	if len(d.Text) > DescribeCap || !strings.HasPrefix(d.Text, "work/busy · active · P2 (by human)") || !strings.Contains(d.Text, "pw know logs work/busy") {
		t.Fatalf("describe is %d characters (cap %d):\n%s", len(d.Text), DescribeCap, d.Text)
	}
	if strings.Contains(d.Text, "\x1b") || !strings.Contains(d.Text, `[human] 29 \x1b[31m`) {
		t.Errorf("describe does not escape a terminal escape or label the writer:\n%s", d.Text)
	}
	if len(d.Decisions) != 5 || len(d.Context) != 10 || len(d.Log) != 10 || len(d.Out["concerns"]) != 30 {
		t.Errorf("describe holds %d decisions, %d context, %d log, %d links", len(d.Decisions), len(d.Context), len(d.Log), len(d.Out["concerns"]))
	}
}
