package know

import (
	"context"
	"strings"
	"testing"

	"github.com/asitha-w/pw-town/internal/api/client"
)

// The Mayor writes a playbook from an investigation, the next one reports that it did not hold and
// corrects it: one node, unreviewed after each of the Mayor's writes, one log line per
// investigation, a replay adding nothing.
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
	if d.Node.UpdatedBy != Mayor || d.Node.Fields["reviewed"] != false || len(d.Log) != 1 ||
		len(d.Out["applies_to"]) != 1 || len(d.Out["learned_from"]) != 1 {
		t.Fatalf("written: %+v log %v out %v", d.Node, d.Log, d.Out)
	}
	text := PlaybookText(&d.Node)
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
	// the overseer reads it; the next investigation finds it did not hold and corrects its limits
	if _, err := Update(ctx, pool, Human, first.Playbook, client.KnowPatch{Fields: map[string]any{"reviewed": true}}); err != nil {
		t.Fatal(err)
	}
	no := false
	if err := Learn(ctx, pool, "ik00002", "work/th-1", nil, Learned{Playbook: first.Playbook, Worked: &no, Note: "B must change the base manifest, not the overlay",
		Fields: map[string]any{"limits": "never merge; change the base manifest, not the overlay"}}); err != nil {
		t.Fatal(err)
	}
	d, _ = Describe(ctx, pool, first.Playbook)
	if d.Node.Fields["reviewed"] != false || len(d.Log) != 2 || !strings.Contains(d.Log[0].Text+d.Log[1].Text, "changed in ik00002: it did not hold. B must change the base manifest, not the overlay") {
		t.Fatalf("corrected: %+v %v", d.Node.Fields, d.Log)
	}
	// a report alone changes no field and leaves the review standing
	if _, err := Update(ctx, pool, Human, first.Playbook, client.KnowPatch{Fields: map[string]any{"reviewed": true}}); err != nil {
		t.Fatal(err)
	}
	yes := true
	if err := Learn(ctx, pool, "ik00003", "", nil, Learned{Playbook: first.Playbook, Worked: &yes}); err != nil {
		t.Fatal(err)
	}
	if d, _ = Describe(ctx, pool, first.Playbook); d.Node.Fields["reviewed"] != true || len(d.Log) != 3 {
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
