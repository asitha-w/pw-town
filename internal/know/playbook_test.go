package know

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/asitha-w/pw-town/internal/api/client"
)

// The Mayor writes a playbook from a Work, the next one reports that it did not hold and
// corrects it: one node, unreviewed after each of the Mayor's writes, one log line per
// Work, a replay adding nothing.
func TestMayorWritesReportsAndCorrectsAPlaybook(t *testing.T) {
	t.Parallel()
	pool, ctx := db(t), context.Background()
	mk(t, pool, Human, "system", "shop", nil)
	mk(t, pool, Human, "work", "th-1", map[string]any{"stage": "done"})
	steps := []any{
		map[string]any{"id": "A", "role": "investigator", "model": "haiku", "uses": []any{"kube"},
			"task": "Say why the pod restarts.", "then": "a limit or a setting in a manifest gives B; else stop"},
		map[string]any{"id": "B", "role": "pr-author", "task": "Change the manifest in a pull request."},
	}
	first := Learned{Playbook: "playbook/shop-crash-loop", Title: "A shop workload crash loops", Summary: "The pod first.",
		Fields: map[string]any{"when": "a deployment in shop restarts", "goal": "it runs without restarts", "steps": steps, "limits": "never merge"}}
	if err := CheckLearned(ctx, pool, first); err != nil {
		t.Fatalf("check: %v", err)
	}
	for range 2 { // the second is a replay
		if err := Learn(ctx, pool, "ik00001", "work/th-1", []string{"system/shop"}, first); err != nil {
			t.Fatalf("learn: %v", err)
		}
	}
	d, err := Describe(ctx, pool, first.Playbook)
	if err != nil {
		t.Fatal(err)
	}
	if d.Node.UpdatedBy != Mayor || reviewed(t, pool, &d.Node) || len(d.Log) != 1 ||
		len(d.Out["applies_to"]) != 1 || len(d.Out["learned_from"]) != 1 {
		t.Fatalf("written: %+v log %v out %v", d.Node, d.Log, d.Out)
	}
	text := PlaybookText(&d.Node, false)
	for _, want := range []string{"not yet read by the overseer", "When: a deployment in shop restarts", "- A · role investigator · model haiku · uses kube",
		"then: a limit or a setting in a manifest gives B; else stop", "Limits: never merge"} {
		if !strings.Contains(text, want) {
			t.Errorf("text lacks %q:\n%s", want, text)
		}
	}
	// the same job under another slug is refused: one playbook per job
	again := first
	again.Playbook = "playbook/shop-pods-restart"
	if err := CheckLearned(ctx, pool, again); err == nil || !strings.Contains(err.Error(), "playbook/shop-crash-loop") {
		t.Fatalf("a second playbook for the same job: %v", err)
	}
	// the overseer reads it; the next Work finds it did not hold and corrects its limits
	if err := Review(ctx, pool, first.Playbook, true); err != nil {
		t.Fatal(err)
	}
	no := false
	if err := Learn(ctx, pool, "ik00002", "work/th-1", nil, Learned{Playbook: first.Playbook, Worked: &no, Note: "B must change the base manifest, not the overlay",
		Fields: map[string]any{"limits": "never merge; change the base manifest, not the overlay"}}); err != nil {
		t.Fatal(err)
	}
	d, _ = Describe(ctx, pool, first.Playbook)
	if reviewed(t, pool, &d.Node) || len(d.Log) != 3 || !strings.Contains(d.Log[0].Text+d.Log[1].Text+d.Log[2].Text, "changed in ik00002: it did not hold. B must change the base manifest, not the overlay") {
		t.Fatalf("corrected: %+v %v", d.Node.Fields, d.Log)
	}
	// a report alone changes no field and leaves the review standing
	if err := Review(ctx, pool, first.Playbook, true); err != nil {
		t.Fatal(err)
	}
	yes := true
	if err := Learn(ctx, pool, "ik00003", "", nil, Learned{Playbook: first.Playbook, Worked: &yes}); err != nil {
		t.Fatal(err)
	}
	if d, _ = Describe(ctx, pool, first.Playbook); !reviewed(t, pool, &d.Node) || len(d.Log) != 5 {
		t.Fatalf("reported: %+v %v", d.Node.Fields, d.Log)
	}
}

// What Learn would refuse is refused when the turn comes in, in words the Mayor can act on.
func TestCheckLearnedRefuses(t *testing.T) {
	t.Parallel()
	pool, ctx := db(t), context.Background()
	for name, c := range map[string]struct {
		l    Learned
		want string
	}{
		"bad id":        {Learned{Playbook: "work/x"}, "playbook/<slug>"},
		"new, no steps": {Learned{Playbook: "playbook/x1", Title: "t", Fields: map[string]any{"goal": "g"}}, "needs title, goal and steps"},
		"step, no task": {Learned{Playbook: "playbook/x2", Title: "t", Fields: map[string]any{"goal": "g", "steps": []any{map[string]any{"id": "A"}}}}, "task"},
		"unknown field": {Learned{Playbook: "playbook/x3", Title: "t", Fields: map[string]any{"goal": "g", "steps": []any{}, "fix": "x"}}, "no field"},
		"not the owner": {Learned{Playbook: "playbook/x4", Title: "t", Fields: map[string]any{"goal": "g", "steps": []any{}, "tags": []any{"a"}}}, "may not write tags"},
	} {
		if err := CheckLearned(ctx, pool, c.l); err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: %v; want %q", name, err, c.want)
		}
	}
}

func reviewed(t *testing.T, q querier, n *client.KnowNode) bool {
	t.Helper()
	at, err := ReviewedAt(context.Background(), q, n.ID, PlaybookVersion(n.Title, n.State, n.Fields))
	if err != nil {
		t.Fatal(err)
	}
	return at != nil
}

// A review is the overseer's alone and holds for one version: reviewed is no field, so the Mayor
// cannot write it; a change of the text by anyone is a version no review covers; the overseer's
// review is logged with its version, once.
func TestReviewedBindsToTheVersion(t *testing.T) {
	t.Parallel()
	pool, ctx := db(t), context.Background()
	steps := []any{map[string]any{"id": "A", "task": "look"}}
	l := Learned{Playbook: "playbook/disk-full", Title: "A disk fills", Summary: "Find what grew.", Fields: map[string]any{"goal": "space", "steps": steps}}
	if err := Learn(ctx, pool, "w1", "", nil, l); err != nil {
		t.Fatal(err)
	}
	self := l
	self.Fields = map[string]any{"reviewed": true}
	if err := CheckLearned(ctx, pool, self); !errors.Is(err, ErrUndeclared) {
		t.Fatalf("the Mayor marked its playbook reviewed (check): %v", err)
	}
	if err := Learn(ctx, pool, "w2", "", nil, self); !errors.Is(err, ErrUndeclared) {
		t.Fatalf("the Mayor marked its playbook reviewed (learn): %v", err)
	}
	if _, err := Update(ctx, pool, Human, l.Playbook, client.KnowPatch{Fields: map[string]any{"reviewed": true}}); !errors.Is(err, ErrUndeclared) {
		t.Fatalf("reviewed is still a field: %v", err)
	}
	n, _ := Get(ctx, pool, l.Playbook)
	v1 := PlaybookVersion(n.Title, n.State, n.Fields)
	for range 2 {
		if err := Review(ctx, pool, l.Playbook, true); err != nil {
			t.Fatal(err)
		}
	}
	tags := []any{"disk"} // not the text: the version and the review stand
	if n, _ = Update(ctx, pool, Human, l.Playbook, client.KnowPatch{Fields: map[string]any{"tags": tags}}); !reviewed(t, pool, n) ||
		PlaybookVersion(n.Title, n.State, n.Fields) != v1 {
		t.Fatalf("tags moved the version or the review: %v", n.Fields)
	}
	goal := "space, and the cause named"
	if n, _ = Update(ctx, pool, Human, l.Playbook, client.KnowPatch{Fields: map[string]any{"goal": goal}}); reviewed(t, pool, n) ||
		PlaybookVersion(n.Title, n.State, n.Fields) == v1 {
		t.Fatalf("the overseer's own edit kept the review: %v", n.Fields)
	}
	if n, _ = Update(ctx, pool, Human, l.Playbook, client.KnowPatch{Fields: map[string]any{"goal": "space"}}); reviewed(t, pool, n) ||
		PlaybookVersion(n.Title, n.State, n.Fields) != v1 {
		t.Fatalf("the text put back word for word is not its version again, or kept its review: %v", n.Fields)
	}
	var logged []string
	rows, _ := pool.Query(ctx, `select text from knowledge.entries where node_id = $1 and key like 'reviewed:%' order by id`, l.Playbook)
	for rows.Next() {
		var s string
		rows.Scan(&s)
		logged = append(logged, s)
	}
	if len(logged) != 1 || logged[0] != "reviewed version "+v1 {
		t.Fatalf("review log: %v", logged)
	}
}

// A playbook file put back word for word by hand is its earlier version again, and needs the
// review again; a rebuild, which reads the same text back, keeps the review.
func TestRestoredByHandNeedsTheReviewAgain(t *testing.T) {
	t.Parallel()
	pool, r := townRepo(t)
	ctx, rel, id := context.Background(), "playbook/cert-expiry.md", "playbook/cert-expiry"
	orig, err := os.ReadFile(filepath.Join(r.Dir, rel))
	if err != nil {
		t.Fatal(err)
	}
	if err := Review(ctx, pool, id, true); err != nil {
		t.Fatal(err)
	}
	if _, err := r.Rebuild(ctx, pool); err != nil {
		t.Fatal(err)
	}
	if n, _ := Get(ctx, pool, id); !reviewed(t, pool, n) {
		t.Fatal("a rebuild took the review away")
	}
	for i, text := range []string{strings.Replace(string(orig), "never by hand.", "never by hand, ever.", 1), string(orig)} {
		write(t, r, rel, text)
		if _, err := r.PickUp(ctx, pool); err != nil || len(r.Problems()) > 0 {
			t.Fatalf("pick-up %d: %v %v", i, err, r.Problems())
		}
		if n, _ := Get(ctx, pool, id); reviewed(t, pool, n) {
			t.Fatalf("hand edit %d kept the review: %s", i, n.State)
		}
	}
}
