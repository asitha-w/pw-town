package know

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/asitha-w/pw-town/internal/api/client"
)

// townRepo is a knowledge folder holding the example town (testdata/town), committed as a person
// would, and its Repo over a fresh database that has read it in.
func townRepo(t *testing.T) (*pgxpool.Pool, *Repo) {
	t.Helper()
	pool, ctx, dir := db(t), context.Background(), t.TempDir()
	if out, err := exec.Command("cp", "-r", "testdata/town/.", dir).CombinedOutput(); err != nil {
		t.Fatalf("%v %s", err, out)
	}
	r, err := OpenRepo(ctx, pool, dir)
	if err != nil {
		t.Fatal(err)
	}
	out, err := r.PickUp(ctx, pool)
	if err != nil || len(r.Problems()) > 0 || out.Read != 5 {
		t.Fatalf("read in: %+v %v %v", out, err, r.Problems())
	}
	return pool, r
}

func gitLog(t *testing.T, r *Repo) string {
	t.Helper()
	out, err := r.git("log", "--format=%s|%(trailers:key=Writer,valueonly)")
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func write(t *testing.T, r *Repo, rel, text string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(r.Dir, rel), []byte(text), 0o644); err != nil {
		t.Fatal(err)
	}
}

// A knowledge folder reached through a link (the core's town folder links it to its mount) is
// read as the folder itself: every file is read in, and a write keeps every node and line.
func TestRepoThroughALink(t *testing.T) {
	t.Parallel()
	pool, ctx, base := db(t), context.Background(), t.TempDir()
	real, link := filepath.Join(base, "mount"), filepath.Join(base, "knowledge")
	if out, err := exec.Command("cp", "-r", "testdata/town/.", real).CombinedOutput(); err != nil {
		t.Fatalf("%v %s", err, out)
	}
	if err := os.Symlink(real, link); err != nil {
		t.Fatal(err)
	}
	r, err := OpenRepo(ctx, pool, link)
	if err != nil {
		t.Fatal(err)
	}
	if out, err := r.PickUp(ctx, pool); err != nil || out.Read != 5 {
		t.Fatalf("read through a link: %+v %v %v", out, err, r.Problems())
	}
	before, _ := os.ReadDir(filepath.Join(real, "work"))
	if err := r.Write(ctx, pool, Who{Writer: Human}, "a line", func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `update knowledge.nodes set updated_at = now() where id = (select min(id) from knowledge.nodes where type = 'work')`)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	var n int
	if err := pool.QueryRow(ctx, `select count(*) from knowledge.nodes`).Scan(&n); err != nil || n != 5 {
		t.Fatalf("after a write through a link the index holds %d nodes, want 5 (%v)", n, err)
	}
	after, _ := os.ReadDir(filepath.Join(real, "work"))
	if len(after) != len(before) {
		t.Fatalf("work files %d before, %d after", len(before), len(after))
	}
}

// A file the operator deletes with git, staged (git rm) or committed by them, takes its node out
// and leaves every later write working: git add refuses a path git no longer has.
func TestHandDeletionThroughGit(t *testing.T) {
	t.Parallel()
	pool, r := townRepo(t)
	ctx := context.Background()
	if _, err := r.git("rm", "-q", "work/work-7.md"); err != nil {
		t.Fatal(err)
	}
	if _, err := r.PickUp(ctx, pool); err != nil {
		t.Fatalf("pick-up after git rm: %v", err)
	}
	if _, err := Get(ctx, pool, "work/work-7"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("a node deleted with git rm is still indexed: %v", err)
	}
	if log := gitLog(t, r); !strings.HasPrefix(log, "hand edit: work/work-7.md|human (hand edit)") {
		t.Fatalf("the deletion was not committed as the operator's:\n%s", log)
	}
	if _, err := r.git("rm", "-q", "person/ana.md"); err != nil {
		t.Fatal(err)
	}
	if _, err := r.git("commit", "-q", "-m", "the operator drops ana"); err != nil {
		t.Fatal(err)
	}
	if _, err := r.PickUp(ctx, pool); err != nil {
		t.Fatalf("pick-up after a committed deletion: %v", err)
	}
	if _, err := Get(ctx, pool, "person/ana"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("a node deleted in the operator's commit is still indexed: %v", err)
	}
	if err := r.Write(ctx, pool, Who{Writer: Human, Via: "session"}, "log", func(tx pgx.Tx) error {
		_, err := AddEntry(ctx, tx, Human, "system/cluster", client.KnowEntryIn{Section: "log", Text: "a write after the deletions"})
		return err
	}); err != nil {
		t.Fatalf("a write after the deletions: %v", err)
	}
}

// Every node of the example town round-trips: the file the core renders from the index reads
// back to the same node as the file it was read from.
func TestEveryNodeRoundTrips(t *testing.T) {
	t.Parallel()
	pool, r := townRepo(t)
	ctx := context.Background()
	files, _ := filepath.Glob(filepath.Join(r.Dir, "*", "*.md"))
	for _, p := range files {
		rel, _ := filepath.Rel(r.Dir, p)
		id := filepath.ToSlash(strings.TrimSuffix(rel, ".md"))
		b, _ := os.ReadFile(p)
		want, err := ParseNode(filepath.Base(id), b)
		if err != nil {
			t.Fatal(err)
		}
		out, err := renderNode(ctx, pool, id)
		if err != nil {
			t.Fatal(err)
		}
		got, err := ParseNode(filepath.Base(id), out)
		if err != nil {
			t.Fatalf("%s rendered does not parse: %v\n%s", id, err, out)
		}
		for i := range want.Entries { // a line the person wrote without a time got one from the index
			if want.Entries[i].At == nil || want.Entries[i].At.Hour() == 0 {
				want.Entries[i].At, got.Entries[i].At = nil, nil
			}
		}
		got.Reviewed, want.Reviewed = "", ""
		if !reflect.DeepEqual(jsonish(got.Fields), jsonish(want.Fields)) || got.Title != want.Title || got.State != want.State ||
			!reflect.DeepEqual(got.Edges, want.Edges) || !reflect.DeepEqual(got.Entries, want.Entries) {
			t.Errorf("%s does not round-trip:\n got %+v\nwant %+v\n%s", id, got, want, out)
		}
	}
}

// A hand edit is picked up, indexed and committed as the operator's; an invalid one is reported,
// left exactly as it is, keeps the node's last good form, and holds the node against writes until
// it is fixed. A deleted file another links to is not taken out.
func TestHandEditsArePickedUpOrHeld(t *testing.T) {
	t.Parallel()
	pool, r := townRepo(t)
	ctx := context.Background()
	write(t, r, "system/cluster.md", "---\ntype: system\ntitle: cluster\nkind: cluster\naccess: kubectl with the cluster connection\n---\n# cluster\n")
	if _, err := r.PickUp(ctx, pool); err != nil {
		t.Fatal(err)
	}
	if n, _ := Get(ctx, pool, "system/cluster"); n.Fields["access"] != "kubectl with the cluster connection" || n.UpdatedBy != Human {
		t.Fatalf("not picked up: %+v", n)
	}
	if log := gitLog(t, r); !strings.HasPrefix(log, "hand edit: system/cluster.md|human (hand edit)") {
		t.Fatalf("not committed as the operator's hand edit:\n%s", log)
	}
	bad := "---\ntype: system\ntitle: cluster\nkind: cluster\nowner: nobody\n---\n# cluster\n"
	write(t, r, "system/cluster.md", bad)
	write(t, r, "work/stray.md", "---\ntype: work\ntitle: stray\nstage: active\n---\n# stray\n\n## Links\n\n- concerns [gone](../system/gone.md)\n")
	if _, err := r.PickUp(ctx, pool); err != nil {
		t.Fatal(err)
	}
	ps := r.Problems()
	if len(ps) != 2 || ps[0].Path != "system/cluster.md" || !strings.Contains(ps[0].Why, `no field "owner"`) ||
		ps[1].Path != "work/stray.md" || !strings.Contains(ps[1].Why, "system/gone") {
		t.Fatalf("problems: %+v", ps)
	}
	if b, _ := os.ReadFile(filepath.Join(r.Dir, "system/cluster.md")); string(b) != bad {
		t.Fatalf("an invalid file was rewritten:\n%s", b)
	}
	if n, _ := Get(ctx, pool, "system/cluster"); n.Fields["access"] != "kubectl with the cluster connection" {
		t.Fatalf("the node lost its last good form: %+v", n)
	}
	if _, err := Get(ctx, pool, "work/stray"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("an invalid new file was indexed: %v", err)
	}
	err := r.Write(ctx, pool, Who{Writer: Human, Via: "session"}, "log", func(tx pgx.Tx) error {
		_, err := AddEntry(ctx, tx, Human, "system/cluster", client.KnowEntryIn{Section: "log", Text: "a write over a held file"})
		return err
	})
	if !errors.Is(err, ErrConflict) {
		t.Fatalf("a write over an invalid hand edit: %v", err)
	}
	if b, _ := os.ReadFile(filepath.Join(r.Dir, "system/cluster.md")); string(b) != bad {
		t.Fatalf("a refused write touched the file:\n%s", b)
	}
	os.Remove(filepath.Join(r.Dir, "system/edge.md")) // person/ana and others link to it
	if _, err := r.PickUp(ctx, pool); err != nil {
		t.Fatal(err)
	}
	if _, err := Get(ctx, pool, "system/edge"); err != nil || !strings.Contains(r.problems["system/edge.md"], "links to it") {
		t.Fatalf("a linked node was taken out: %v %v", err, r.Problems())
	}
}

// A write from an agent and a hand edit of the same node: the hand edit is committed first as the
// operator's, the agent's write goes on top of it, and both are in the file and in git.
func TestHandEditThenAgentWrite(t *testing.T) {
	t.Parallel()
	pool, r := townRepo(t)
	ctx := context.Background()
	b, _ := os.ReadFile(filepath.Join(r.Dir, "system/edge.md"))
	write(t, r, "system/edge.md", strings.Replace(string(b), "TLS ends here.", "TLS ends here, on port 443.", 1))
	err := r.Write(ctx, pool, Who{Writer: Mayor, Run: "run-3", Work: "work-9"}, "work-9: log", func(tx pgx.Tx) error {
		_, err := AddEntry(ctx, tx, Mayor, "system/edge", client.KnowEntryIn{Section: "log", Text: "the Mayor saw the edge"})
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	b, _ = os.ReadFile(filepath.Join(r.Dir, "system/edge.md"))
	if !strings.Contains(string(b), "on port 443") || !strings.Contains(string(b), "[producer:mayor] the Mayor saw the edge") {
		t.Fatalf("both writes are not in the file:\n%s", b)
	}
	if log := gitLog(t, r); !strings.HasPrefix(log, "work-9: log|producer:mayor\n\nhand edit: system/edge.md|human (hand edit)") &&
		!strings.HasPrefix(log, "work-9: log|producer:mayor\nhand edit: system/edge.md|human (hand edit)") {
		t.Fatalf("git log:\n%s", log)
	}
}

// The review mark is no field and no file: a file that says reviewed: true changes nothing, the
// operator's review shows in the file, and an edit of the playbook's text in the file is a new
// version no review covers.
func TestReviewIsNotInTheFile(t *testing.T) {
	t.Parallel()
	pool, r := townRepo(t)
	ctx := context.Background()
	p := "playbook/cert-expiry.md"
	b, _ := os.ReadFile(filepath.Join(r.Dir, p))
	write(t, r, p, strings.Replace(string(b), "limits:", "reviewed: true\nlimits:", 1))
	if _, err := r.PickUp(ctx, pool); err != nil || len(r.Problems()) > 0 {
		t.Fatal(err, r.Problems())
	}
	n, _ := Get(ctx, pool, "playbook/cert-expiry")
	if reviewed(t, pool, n) {
		t.Fatal("a file edit marked the playbook reviewed")
	}
	if err := r.Write(ctx, pool, Who{Writer: Human, Via: "session"}, "review", func(tx pgx.Tx) error {
		return Review(ctx, tx, n.ID, true)
	}); err != nil {
		t.Fatal(err)
	}
	b, _ = os.ReadFile(filepath.Join(r.Dir, p))
	v := PlaybookVersion(n.Title, n.State, n.Fields)
	if !strings.Contains(string(b), "reviewed: "+v+" ") || !reviewed(t, pool, n) {
		t.Fatalf("the review is not shown:\n%s", b)
	}
	write(t, r, p, strings.Replace(string(b), "never renew by hand", "never renew by hand; ask first", 1))
	if _, err := r.PickUp(ctx, pool); err != nil || len(r.Problems()) > 0 {
		t.Fatal(err, r.Problems())
	}
	if n, _ = Get(ctx, pool, n.ID); reviewed(t, pool, n) || PlaybookVersion(n.Title, n.State, n.Fields) == v {
		t.Fatalf("an edit of the text kept the review: %+v", n.Fields)
	}
}

// A token-shaped string never reaches a file: an agent's write is masked before the index and the
// file, and a hand edit with one is refused and never committed.
func TestTokensNeverReachAFile(t *testing.T) {
	t.Parallel()
	pool, r := townRepo(t)
	ctx := context.Background()
	tok := "ghp_" + strings.Repeat("a1B2", 9)
	err := r.Write(ctx, pool, Who{Writer: Mayor, Work: "work-9"}, "log", func(tx pgx.Tx) error {
		if _, err := AddEntry(ctx, tx, Mayor, "playbook/cert-expiry", client.KnowEntryIn{Section: "log", Text: "the worker printed " + tok}); err != nil {
			return err
		}
		_, err := Update(ctx, tx, Mayor, "playbook/cert-expiry", client.KnowPatch{Fields: map[string]any{"cause": "token " + tok + " expired"}})
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	out, _ := exec.Command("grep", "-r", tok, r.Dir).CombinedOutput()
	var n int
	pool.QueryRow(ctx, `select count(*) from knowledge.entries where text like '%' || $1 || '%'`, tok).Scan(&n)
	if len(out) > 0 || n > 0 {
		t.Fatalf("a token reached the folder or the index: %s %d", out, n)
	}
	write(t, r, "person/ana.md", "---\ntype: person\ntitle: Ana\nrole: "+tok+"\n---\n# Ana\n")
	if _, err := r.PickUp(ctx, pool); err != nil {
		t.Fatal(err)
	}
	if ps := r.Problems(); len(ps) != 1 || !strings.Contains(ps[0].Why, "looks like a token") {
		t.Fatalf("problems: %+v", ps)
	}
	if all, err := r.git("log", "-p"); err != nil || strings.Contains(all, tok) {
		t.Fatalf("a file with a token was committed: %v", err)
	}
}

// OpenRepo refuses a folder without git while the index holds nodes: that town moves first.
func TestOpenRefusesATownThatHasNotMoved(t *testing.T) {
	t.Parallel()
	pool, ctx := db(t), context.Background()
	mk(t, pool, Human, "system", "shop", nil)
	if _, err := OpenRepo(ctx, pool, t.TempDir()); err == nil || !strings.Contains(err.Error(), "move-knowledge.sh") {
		t.Fatalf("opened: %v", err)
	}
}

// A git that hangs is cut at GitTimeout: a write holds the knowledge lock and a transaction.
func TestGitTimeout(t *testing.T) {
	bin := t.TempDir()
	os.WriteFile(filepath.Join(bin, "git"), []byte("#!/bin/sh\nexec sleep 30\n"), 0o755)
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	was := GitTimeout
	GitTimeout = 200 * time.Millisecond
	t.Cleanup(func() { GitTimeout = was })
	start := time.Now()
	if _, err := (&Repo{Dir: t.TempDir()}).git("status"); err == nil || time.Since(start) > 10*time.Second {
		t.Fatalf("a hung git: %v after %s", err, time.Since(start))
	}
}
