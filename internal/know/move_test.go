package know

import (
	"context"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/asitha-w/pw-town/internal/api/client"
	"github.com/asitha-w/pw-town/internal/store"
	"github.com/asitha-w/pw-town/internal/store/storetest"
)

// fakeDocker is the docker scripts/move-knowledge.sh calls in TestMoveKnowledge: inspect finds the
// town's Postgres and a stopped core, and exec runs psql's input on the test database, printing
// rows as psql -qAt does.
func fakeDocker() {
	args := os.Args[len(os.Args)-len(strings.Fields(os.Getenv("PW_FAKE_DOCKER_ARGS"))):]
	switch {
	case args[0] == "inspect" && strings.HasSuffix(args[len(args)-1], "-core-1"):
		fmt.Println("false")
	case args[0] == "inspect":
	case args[0] == "exec":
		in, _ := io.ReadAll(os.Stdin)
		ctx := context.Background()
		conn, err := pgx.Connect(ctx, os.Getenv("PW_FAKE_DOCKER_DB"))
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		rs, err := conn.PgConn().Exec(ctx, string(in)).ReadAll()
		for _, r := range rs {
			for _, row := range r.Rows {
				cols := make([]string, len(row))
				for i, c := range row {
					cols[i] = string(c)
				}
				fmt.Println(strings.Join(cols, "|"))
			}
		}
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(3)
		}
	}
	os.Exit(0)
}

func TestFakeDocker(t *testing.T) {
	if os.Getenv("PW_FAKE_DOCKER_DB") == "" {
		t.Skip("the docker of TestMoveKnowledge")
	}
	fakeDocker()
}

// A town of the old shape (knowledge only in the database, reviewed a field, embeddings) moves to
// files: a dry run changes nothing; --apply writes one file and commit per node, carries the
// review, and refuses to run twice; the index rebuilt from the files alone has every node, entry,
// link and review, finds what it found, and --check proves it and drops the snapshot.
func TestMoveKnowledge(t *testing.T) {
	t.Parallel()
	pool, url := storetest.New(t)
	ctx := context.Background()
	if err := store.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	if err := LoadBuiltins(ctx, pool); err != nil {
		t.Fatal(err)
	}
	mk(t, pool, Human, "system", "shop", map[string]any{"kind": "namespace", "aliases": []any{"store", "webshop"}, BodyField: "The shop.\n\n## Gotchas\n\n- slow at noon"})
	if _, err := Create(ctx, pool, Human, client.KnowNew{Type: "system", Slug: "db", Title: "the [primary] database", State: "fine"}); err != nil {
		t.Fatal(err)
	}
	mk(t, pool, Human, "work", "shop-12", map[string]any{"stage": "active"})
	for _, e := range []client.KnowEdge{{Src: "work/shop-12", Rel: "concerns", Dst: "system/shop", By: Human},
		{Src: "system/shop", Rel: "depends_on", Dst: "system/db", By: Human}, {Src: "work/shop-12", Rel: "concerns", Dst: "system/db", By: "producer:work"}} {
		if _, err := Link(ctx, pool, e.By, e, true); err != nil {
			t.Fatal(err)
		}
	}
	for _, e := range []struct {
		by string
		in client.KnowEntryIn
	}{
		{Human, client.KnowEntryIn{Section: "decision", Text: "cap retries at 3", Key: "d1"}},
		{Human, client.KnowEntryIn{Section: "log", Text: "line one\ttab\\ and \"quotes\"\nline two\n  indented"}},
		{Human, client.KnowEntryIn{Section: "context", Text: "the retry budget", Ref: "https://example.org/retries"}},
		{"producer:work", client.KnowEntryIn{Section: "log", Text: "[human] said so, the work wrote it"}},
		{Human, client.KnowEntryIn{Section: "log", Text: "2026-01-01 starts like a date"}},
	} {
		if _, err := AddEntry(ctx, pool, e.by, "work/shop-12", e.in); err != nil {
			t.Fatal(err)
		}
	}
	steps := []any{map[string]any{"id": "A", "task": "look", "uses": []any{"kube"}}}
	for _, slug := range []string{"slow-shop", "full-disk"} {
		if err := Learn(ctx, pool, "w1", "work/shop-12", []string{"system/shop"}, Learned{Playbook: "playbook/" + slug, Title: "A " + slug, Summary: "Look first.",
			Fields: map[string]any{"goal": "it is fast", "steps": steps}}); err != nil {
			t.Fatal(err)
		}
	}
	if err := Review(ctx, pool, "playbook/slow-shop", true); err != nil {
		t.Fatal(err)
	}
	type state struct{ nodes, entries, edges, reviews, hits string }
	snap := func(pool *pgxpool.Pool) (s state) {
		pool.QueryRow(ctx, `select string_agg(id || title || coalesce(state, '') || fields::text, ',' order by id) from knowledge.nodes`).Scan(&s.nodes)
		pool.QueryRow(ctx, `select string_agg(node_id || section || at::text || text || coalesce(ref, '') || by || coalesce(key, ''), ',' order by node_id, at, text) from knowledge.entries`).Scan(&s.entries)
		pool.QueryRow(ctx, `select string_agg(src || rel || dst || by, ',' order by src, rel, dst) from knowledge.edges`).Scan(&s.edges)
		pool.QueryRow(ctx, `select string_agg(playbook || version, ',' order by playbook) from knowledge.reviews`).Scan(&s.reviews)
		for _, q := range []string{"retry storm shop", "primary database", "slow shop"} {
			hits, _ := Find(ctx, pool, client.KnowFind{Q: q})
			for _, h := range hits {
				s.hits += fmt.Sprintf("%s %.5f,", h.ID, h.Score)
			}
		}
		return s
	}
	want := snap(pool)
	if want.reviews == "" || !strings.Contains(want.hits, "system/db") {
		t.Fatalf("the town to move: %+v", want)
	}
	// back to the old shape: the review a field, embeddings, entries at any time
	for _, q := range []string{
		`create extension if not exists vector`,
		`alter table knowledge.nodes drop column hash, add column embedding vector(384), add column embedded_at timestamptz`,
		`alter table knowledge.entries add column embedding vector(384)`,
		`update knowledge.nodes set embedding = array_fill(0.1, array[384])::vector, embedded_at = now() where id = 'system/shop'`,
		`update knowledge.nodes n set fields = fields || jsonb_build_object('reviewed', exists (select from knowledge.reviews r where r.playbook = n.id)) where type = 'playbook'`,
		`drop table knowledge.reviews`,
		`update knowledge.entries set at = at + interval '0.25 seconds' where key = 'd1'`,
	} {
		if _, err := pool.Exec(ctx, q); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}

	town := t.TempDir()
	os.WriteFile(filepath.Join(town, "town.yaml"), []byte("id: twn-abc123\nname: test\n"), 0o644)
	bin := t.TempDir()
	shim := fmt.Sprintf("#!/bin/sh\nPW_FAKE_DOCKER_ARGS=\"$*\" exec %q -test.run='^TestFakeDocker$' \"$@\"\n", os.Args[0])
	os.WriteFile(filepath.Join(bin, "docker"), []byte(shim), 0o755)
	move := func(args ...string) (string, error) {
		cmd := exec.Command("sh", append([]string{"../../scripts/move-knowledge.sh", town}, args...)...)
		cmd.Env = append(os.Environ(), "PATH="+bin+":"+os.Getenv("PATH"), "PW_FAKE_DOCKER_DB="+url)
		out, err := cmd.CombinedOutput()
		return string(out), err
	}
	out, err := move()
	if err != nil || !strings.Contains(out, "TARGET: database pwtown in container pw-abc123-postgres-1") || !strings.Contains(out, "reviewed, to carry: playbook/slow-shop") ||
		!strings.Contains(out, "dry run") {
		t.Fatalf("dry run: %v\n%s", err, out)
	}
	if _, err := os.Stat(filepath.Join(town, "knowledge")); !os.IsNotExist(err) {
		t.Fatalf("the dry run made the folder: %v", err)
	}
	if out, err = move("--apply"); err != nil || !strings.Contains(out, "done: 5 node file(s)") {
		t.Fatalf("apply: %v\n%s", err, out)
	}
	if out, err = move("--apply"); err != nil || !strings.Contains(out, "has moved") {
		t.Fatalf("apply again: %v\n%s", err, out)
	}
	var vector bool
	pool.QueryRow(ctx, `select exists (select from pg_extension where extname = 'vector')`).Scan(&vector)
	if vector {
		t.Fatal("the vector extension stayed")
	}

	r, err := OpenRepo(ctx, pool, filepath.Join(town, "knowledge"))
	if err != nil {
		t.Fatal(err)
	}
	ix, err := r.Rebuild(ctx, pool)
	if err != nil || len(ix.Problems) > 0 || ix.Read != 5 {
		t.Fatalf("rebuild: %+v %v", ix, err)
	}
	if got := snap(pool); got != want {
		t.Fatalf("the index from the files:\n got %+v\nwant %+v", got, want)
	}
	if n, _ := Get(ctx, pool, "work/shop-12"); n.UpdatedBy != Human || n.Version != 1 {
		t.Fatalf("work/shop-12 from git: %+v", n)
	}
	if out, err = move("--check"); err != nil || strings.Contains(out, "\nlost ") || !strings.Contains(out, "counts playbook: 2 before, 2 after") ||
		!strings.Contains(out, "nothing lost") {
		t.Fatalf("check: %v\n%s", err, out)
	}
	var left bool
	pool.QueryRow(ctx, `select exists (select from pg_tables where schemaname = 'knowledge' and tablename like 'moved_%')`).Scan(&left)
	if left {
		t.Fatal("the snapshot stayed after a good check")
	}
}
