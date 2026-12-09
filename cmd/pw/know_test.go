package main

import (
	"bytes"
	"context"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/asitha-w/pw-town/internal/api"
	"github.com/asitha-w/pw-town/internal/api/client"
	"github.com/asitha-w/pw-town/internal/know"
	"github.com/asitha-w/pw-town/internal/store"
	"github.com/asitha-w/pw-town/internal/store/storetest"
)

// knowCore serves the API over a fresh database with the built-in types; pw talks to it as the Mayor.
func knowCore(t *testing.T) *pgxpool.Pool {
	pool, _ := storetest.New(t)
	ctx := context.Background()
	if err := store.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	if err := know.LoadBuiltins(ctx, pool); err != nil {
		t.Fatal(err)
	}
	tok := api.NewToken("pwm_")
	ts := httptest.NewServer((&api.Server{Pool: pool, Tokens: api.Tokens{api.Session: api.HashToken(tok)}}).Handler())
	t.Cleanup(ts.Close)
	cl = client.New(ts.URL, tok)
	t.Cleanup(func() { cl = nil })
	return pool
}

// pw runs one pw command and returns its stdout.
func pw(t *testing.T, args ...string) (string, error) {
	t.Helper()
	root := newRoot()
	var out bytes.Buffer
	root.SetOut(&out)
	root.SetArgs(args)
	err := root.Execute()
	return out.String(), err
}

// new then link then describe shows the link from both ends; link twice is a no-op; block sets
// the stage; a stale write is exit 1.
func TestKnowNewLinkDescribe(t *testing.T) {
	knowCore(t)
	for _, args := range [][]string{
		{"know", "new", "work", "platform-431", "--title", "Retry storm", "--field", "stage=active", "--field", "priority=2"},
		{"know", "new", "system", "shop", "--title", "the shop namespace"},
		{"know", "new", "work", "platform-77", "--title", "Upgrade", "--field", "stage=active"},
		{"know", "link", "431", "concerns", "system/shop"},
		{"know", "decide", "431", "cap retries at 3", "--key", "d1"},
		{"know", "context", "431", "the client retries on 503", "--ref", "docs/retry.md"},
		{"know", "log", "431", "PR opened\nsecond line"},
	} {
		if out, err := pw(t, args...); err != nil {
			t.Fatalf("pw %v: %q %v", args, out, err)
		}
	}
	if out, err := pw(t, "know", "link", "431", "concerns", "system/shop"); err != nil || !strings.Contains(out, "already linked; nothing changed") {
		t.Errorf("link twice: %q %v", out, err)
	}
	out, err := pw(t, "know", "describe", "431")
	if err != nil || !strings.Contains(out, "-> concerns (1) system/shop") || !strings.Contains(out, "[human] cap retries at 3") ||
		!strings.Contains(out, "the client retries on 503 -> docs/retry.md") || !strings.Contains(out, "work/platform-431 · active · P2 (by human)") {
		t.Errorf("describe work/platform-431:\n%s %v", out, err)
	}
	if out, err := pw(t, "know", "describe", "system/shop"); err != nil || !strings.Contains(out, "<- concerns (1) work/platform-431") {
		t.Errorf("describe system/shop:\n%s %v", out, err)
	}
	if _, err := pw(t, "know", "new", "work", "platform-78", "--title", "Second blocker", "--field", "stage=active", "--field", `aliases=["upgrade two"]`); err != nil {
		t.Fatal(err)
	}
	if out, err := pw(t, "know", "block", "431", "--on", "77", "--on", "78"); err != nil ||
		!strings.Contains(out, "work/platform-431 blocked_by work/platform-78: linked") || !strings.HasSuffix(out, "work/platform-431: stage blocked\n") {
		t.Errorf("block: %q %v", out, err)
	}
	if _, err := pw(t, "know", "block", "77", "--on", "431"); exitCode(err) != ExitError || !strings.Contains(err.Error(), "cycle") {
		t.Errorf("block closing a cycle: %v; want exit 1 naming the cycle", err)
	}
	if out, err := pw(t, "know", "unblock", "431", "--on", "77"); err != nil || out != "work/platform-431 blocked_by work/platform-77: unlinked\n" {
		t.Errorf("unblock --on: %q %v", out, err)
	}
	if out, err := pw(t, "know", "unblock", "431"); err != nil || out != "work/platform-431 blocked_by work/platform-78: unlinked\n" {
		t.Errorf("unblock all: %q %v", out, err)
	}
	if out, err := pw(t, "know", "unblock", "431"); err != nil || out != "work/platform-431: not blocked on anything\n" {
		t.Errorf("unblock with no blockers: %q %v", out, err)
	}
	if out, err := pw(t, "know", "get", "431", "--json"); err != nil || !strings.Contains(out, `"stage":"blocked"`) {
		t.Errorf("get after block: %q %v", out, err)
	}
	if out, err := pw(t, "know", "logs", "431", "-n", "1"); err != nil || !strings.Contains(out, "[human] PR opened\\nsecond line") {
		t.Errorf("logs: %q %v", out, err)
	}
	_, err = pw(t, "know", "state", "431", "waits on review", "--version", "1")
	if exitCode(err) != ExitError || !strings.Contains(err.Error(), "HTTP 409") {
		t.Errorf("stale state: %v; want exit 1 with the 409", err)
	}
	if _, err := pw(t, "know", "new", "work", "platform-77", "--title", "x", "--field", "stage=active"); exitCode(err) != ExitError {
		t.Errorf("new over an existing id: %v; want exit 1", err)
	}
	if out, err := pw(t, "know", "find", "retry", "storm", "--type", "work"); err != nil || !strings.HasPrefix(out, "work    work/platform-431") {
		t.Errorf("find: %q %v", out, err)
	}
	if out, err := pw(t, "know", "find", "nothing like it"); err != nil || out != "no matches\n" {
		t.Errorf("find without a match: %q %v", out, err)
	}
	if _, err := pw(t, "know", "set", "431", "gh_state=open"); exitCode(err) != ExitStopped {
		t.Errorf("human setting gh_state: %v; want exit 4", err)
	}
}

// Every know verb has --json and help text.
func TestEveryKnowVerbHasJSON(t *testing.T) {
	var verbs int
	for _, c := range newKnow().Commands() {
		verbs++
		if c.Flags().Lookup("json") == nil || c.Short == "" || c.Long == "" {
			t.Errorf("pw know %s: --json %v, short %q, long %q", c.Name(), c.Flags().Lookup("json") != nil, c.Short, c.Long)
		}
	}
	if verbs != 18 {
		t.Errorf("%d know verbs; want 18 (find get describe logs new set state log decide context link unlink fold block unblock import dump load)", verbs)
	}
}

// The example bundle imports whole; the fields the import may not write as human (gh_state
// belongs to the GitHub sweep) are skipped and listed; a second import changes nothing.
func TestKnowImport(t *testing.T) {
	pool := knowCore(t)
	src, _ := filepath.Abs("../../internal/know/testdata/bundle")
	out, err := pw(t, "know", "import", src)
	if err != nil || !strings.HasPrefix(out, "import: 16 node(s) created, 0 updated, 0 stub(s), 17 entr(ies), 20 edge(s) added\n") ||
		!strings.Contains(out, "skipped gh_state on 6 node(s): not yours to write") {
		t.Fatalf("import: %q %v", out, err)
	}
	var versions, entries int
	pool.QueryRow(context.Background(), `SELECT sum(version), (SELECT count(*) FROM knowledge.entries) FROM knowledge.nodes`).Scan(&versions, &entries)
	if out, err := pw(t, "know", "import", src); err != nil || !strings.HasPrefix(out, "import: 0 node(s) created, 0 updated, 0 stub(s), 0 entr(ies), 0 edge(s) added\n") {
		t.Errorf("import again: %q %v", out, err)
	}
	var v2, e2 int
	pool.QueryRow(context.Background(), `SELECT sum(version), (SELECT count(*) FROM knowledge.entries) FROM knowledge.nodes`).Scan(&v2, &e2)
	if v2 != versions || e2 != entries {
		t.Errorf("a second import changed versions %d -> %d, entries %d -> %d", versions, v2, entries, e2)
	}
}

// A type the town does not have is refused before anything is written.
func TestKnowImportUnknownType(t *testing.T) {
	pool := knowCore(t)
	dir := t.TempDir()
	os.MkdirAll(filepath.Join(dir, "playbooks"), 0o755)
	os.WriteFile(filepath.Join(dir, "playbooks", "drain.md"), []byte("---\ntype: gadget\ntitle: drain a node\n---\n# drain a node\n"), 0o644)
	if _, err := pw(t, "know", "import", dir); exitCode(err) != ExitError || !strings.Contains(err.Error(), "gadget") {
		t.Fatalf("an unknown type: %v; want exit 1 naming it", err)
	}
	var nodes int
	pool.QueryRow(context.Background(), `SELECT count(*) FROM knowledge.nodes`).Scan(&nodes)
	if nodes != 0 {
		t.Fatalf("%d nodes written by a refused import", nodes)
	}
}

// A Context line without a ref takes its first URL as the ref; without one it is a log line.
func TestKnowImportContextWithoutRef(t *testing.T) {
	knowCore(t)
	dir := t.TempDir()
	os.MkdirAll(filepath.Join(dir, "work"), 0o755)
	os.WriteFile(filepath.Join(dir, "work", "a.b-1.md"), []byte("---\ntype: work\ntitle: one\nstage: active\n---\n# one\n\n## Context\n\n- waits on https://example.com/pr/2 (review)\n- a note with no link\n"), 0o644)
	if out, err := pw(t, "know", "import", dir); err != nil || !strings.HasPrefix(out, "import: 1 node(s) created, 0 updated, 0 stub(s), 2 entr(ies), 0 edge(s) added") {
		t.Fatalf("import: %q %v", out, err)
	}
	if out, err := pw(t, "know", "logs", "work/a-b-1"); err != nil || !strings.Contains(out, "a note with no link") {
		t.Errorf("logs of work/a-b-1: %q %v", out, err)
	}
	if out, err := pw(t, "know", "describe", "work/a-b-1"); err != nil || !strings.Contains(out, "https://example.com/pr/2") {
		t.Errorf("describe of work/a-b-1: %q %v", out, err)
	}
}

// find --since keeps only the nodes active in the window: a node's newest entry, or its last change.
func TestKnowFindSince(t *testing.T) {
	pool := knowCore(t)
	for _, slug := range []string{"old-retry", "new-retry"} {
		if _, err := pw(t, "know", "new", "work", slug, "--title", "retry storm "+slug, "--field", "stage=active"); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := pool.Exec(context.Background(), `UPDATE knowledge.nodes SET updated_at = now() - interval '10 days' WHERE id = 'work/old-retry'`); err != nil {
		t.Fatal(err)
	}
	out, err := pw(t, "know", "find", "retry", "storm", "--since", "24h")
	if err != nil || !strings.Contains(out, "work/new-retry") || strings.Contains(out, "work/old-retry") {
		t.Errorf("--since 24h: %q %v", out, err)
	}
	if out, err := pw(t, "know", "find", "retry", "storm", "--since", "30d"); err != nil || !strings.Contains(out, "work/old-retry") {
		t.Errorf("--since 30d: %q %v", out, err)
	}
	if _, err := pw(t, "know", "find", "retry", "--since", "soon"); err == nil {
		t.Error("--since soon was accepted")
	}
}

// A playbook is a node like any other: made with its steps, given its sentence, linked to the system,
// read by the overseer, found by its words.
func TestKnowPlaybook(t *testing.T) {
	knowCore(t)
	for _, a := range [][]string{
		{"know", "new", "system", "queue", "--title", "the queue"},
		{"know", "new", "playbook", "responder-refused", "--title", "a responder step is refused a login", "--field", `steps=[{"id": "A", "role": "investigator", "task": "list the login in the watch header, then propose it again"}]`},
		{"know", "set", "playbook/responder-refused", "reviewed=true"},
		{"know", "state", "playbook/responder-refused", "add the login to the watch's connections"},
		{"know", "link", "playbook/responder-refused", "applies_to", "system/queue"},
	} {
		if out, err := pw(t, a...); err != nil {
			t.Fatalf("pw %v: %q %v", a, out, err)
		}
	}
	if out, err := pw(t, "know", "find", "responder", "refused", "--type", "playbook"); err != nil || !strings.HasPrefix(out, "playbook playbook/responder-refused") {
		t.Errorf("find --type playbook: %q %v", out, err)
	}
	if _, err := pw(t, "know", "new", "playbook", "empty", "--title", "x", "--field", `steps=[{"id": "A"}]`); err == nil {
		t.Error("a playbook step with no task was accepted")
	}
}

// fold: the digest stands for the folded nodes in find; --folded shows them; nothing is deleted.
func TestKnowFold(t *testing.T) {
	knowCore(t)
	for _, slug := range []string{"digest-queue", "queue-lag-1", "queue-lag-2"} {
		if out, err := pw(t, "know", "new", "work", slug, "--title", "queue lag "+slug, "--field", "stage=done"); err != nil {
			t.Fatalf("new %s: %q %v", slug, out, err)
		}
	}
	if out, err := pw(t, "know", "fold", "work/digest-queue", "work/queue-lag-1", "work/queue-lag-2"); err != nil || out != "work/digest-queue folds 2 node(s)\n" {
		t.Fatalf("fold: %q %v", out, err)
	}
	out, err := pw(t, "know", "find", "queue", "lag")
	if err != nil || !strings.Contains(out, "work/digest-queue") || strings.Contains(out, "work/queue-lag-1") {
		t.Errorf("find after fold: %q %v", out, err)
	}
	if out, err := pw(t, "know", "find", "queue", "lag", "--folded"); err != nil || !strings.Contains(out, "work/queue-lag-1") {
		t.Errorf("find --folded: %q %v", out, err)
	}
	if out, err := pw(t, "know", "describe", "work/digest-queue"); err != nil || !strings.Contains(out, "folds") || !strings.Contains(out, "work/queue-lag-2") {
		t.Errorf("the digest's links: %q %v", out, err)
	}
}

// A dump loads into a town with only the built-in types: nodes, entries, edges, a runbook (a type
// of the town's own) and a playbook survive with their counts; an entry's idempotency key still
// replays; find finds a loaded node; a second load is refused unless --replace.
func TestKnowDumpLoad(t *testing.T) {
	ctx := context.Background()
	src := knowCore(t)
	for _, args := range [][]string{
		{"know", "new", "system", "shop", "--title", "the shop namespace"},
		{"know", "new", "work", "shop-12", "--title", "Checkout retry storm", "--field", "stage=active"},
		{"know", "link", "work/shop-12", "concerns", "system/shop"},
		{"know", "decide", "work/shop-12", "cap retries at 3", "--key", "d1"},
		{"know", "log", "work/shop-12", "line one\ttab\\ and \"quotes\"\nline two"},
	} {
		if out, err := pw(t, args...); err != nil {
			t.Fatalf("pw %v: %q %v", args, out, err)
		}
	}
	for _, q := range []string{
		`insert into knowledge.types (name, schema) values ('runbook', '{"type": "object"}')`,
		`insert into knowledge.nodes (id, type, title, updated_by) values ('runbook/restart-shop', 'runbook', 'Restart the shop', 'human')`,
		`insert into knowledge.nodes (id, type, title, state, updated_by) values ('playbook/slow-shop', 'playbook', 'A slow shop', 'reviewed', 'producer:work')`,
		`insert into knowledge.edges (src, rel, dst, by) values ('runbook/restart-shop', 'concerns', 'system/shop', 'human')`,
		`update knowledge.nodes set embedding = array_fill(0.1, array[384])::vector, embedded_at = now() where id = 'system/shop'`,
	} {
		if _, err := src.Exec(ctx, q); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	file := filepath.Join(t.TempDir(), "knowledge.sql")
	if out, err := pw(t, "know", "dump", file); err != nil {
		t.Fatalf("dump: %q %v", out, err)
	}
	counts := func(pool *pgxpool.Pool) (c [4]int) {
		pool.QueryRow(ctx, `select (select count(*) from knowledge.types), (select count(*) from knowledge.nodes), (select count(*) from knowledge.entries),
			(select count(*) from knowledge.edges)`).Scan(&c[0], &c[1], &c[2], &c[3])
		return c
	}
	want := counts(src)

	dst := knowCore(t)
	out, err := pw(t, "know", "load", file)
	if err != nil || counts(dst) != want || !strings.Contains(out, "load: 4 node(s) (0 replaced)") {
		t.Fatalf("load: %q %v; counts %v, want %v", out, err, counts(dst), want)
	}
	var text string
	var embedded bool
	dst.QueryRow(ctx, `select text from knowledge.entries where node_id = 'work/shop-12' and section = 'log'`).Scan(&text)
	dst.QueryRow(ctx, `select embedding is not null or embedded_at is not null from knowledge.nodes where id = 'system/shop'`).Scan(&embedded)
	if text != "line one\ttab\\ and \"quotes\"\nline two" || embedded {
		t.Fatalf("log entry %q, embedded %v", text, embedded)
	}
	if out, err := pw(t, "know", "decide", "work/shop-12", "cap retries at 3", "--key", "d1"); err != nil || counts(dst) != want {
		t.Fatalf("a replayed key wrote: %q %v %v", out, err, counts(dst))
	}
	for _, q := range []string{"retry storm", "Restart the shop", "slow shop"} {
		if out, err := pw(t, "know", "find", q); err != nil || !strings.Contains(out, "/") {
			t.Fatalf("find %q: %q %v", q, out, err)
		}
	}
	if out, err := pw(t, "know", "load", file); err == nil || !strings.Contains(err.Error(), "already has 4 of the file's nodes") {
		t.Fatalf("a second load: %q %v", out, err)
	}
	if out, err := pw(t, "know", "load", "--replace", file); err != nil || counts(dst) != want || !strings.Contains(out, "(4 replaced)") {
		t.Fatalf("load --replace: %q %v %v", out, err, counts(dst))
	}
}
