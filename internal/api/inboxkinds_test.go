package api

import (
	"context"
	"testing"

	"github.com/asitha-w/pw-town/internal/flow"
)

// TestAnswerAction: an answer that asks nothing of the overseer opens no inbox row and leaves its
// Thread unread; one that asks for a merge opens a merge row whose title opens with the kind, and
// pw inbox done closes it.
func TestAnswerAction(t *testing.T) {
	l := startLiveTown(t)
	ctx := context.Background()
	action := "none"
	startFakeSteps(t, l, func(in flow.StepIn, n int) flow.StepOut {
		if promptKind(in.Prompt) == ":judge" {
			answer := map[string]string{"none": "the pods are fine", "merge": "Merge shop#12: it fixes the probe\n\nwhy"}[action]
			return result(map[string]any{"verdict": "answer", "answer": answer, "action": action,
				"evidence": []map[string]string{{"node": "system/shop", "note": "n"}}})
		}
		return quickInvestigation(in, n)
	})
	rows := func(threadID string) (n int, kind, title, id string) {
		l.srv.Pool.QueryRow(ctx, `select count(*), coalesce(min(kind), ''), coalesce(min(title), ''), coalesce(min(id), '')
			from town.inbox where thread_id = $1 and state = 'open'`, threadID).Scan(&n, &kind, &title, &id)
		return
	}

	a, inv := openThread(t, l, "ask/none")
	awaitInvestigation(t, l.srv.Core.F.Ctx, inv)
	l.srv.Pool.Exec(ctx, `update town.threads set seen_at = now(), seen_by = 'session' where id = $1`, a)
	var again map[string]string
	if err := post(ctx, l.session, "/v1/threads/"+a+"/reinvestigate", map[string]string{}, &again); err != nil {
		t.Fatal(err)
	}
	if out := awaitInvestigation(t, l.srv.Core.F.Ctx, again["investigation"]); out.Outcome != "answered" {
		t.Fatalf("none: %+v", out)
	}
	var seen bool
	l.srv.Pool.QueryRow(ctx, `select seen_at is not null from town.threads where id = $1`, a).Scan(&seen)
	if n, _, _, _ := rows(a); n != 0 || seen {
		t.Fatalf("an answer that asks nothing: %d open rows, seen %v", n, seen)
	}

	action = "merge"
	b, inv := openThread(t, l, "ask/merge")
	awaitInvestigation(t, l.srv.Core.F.Ctx, inv)
	n, kind, title, id := rows(b)
	if n != 1 || kind != "merge" || title != "Merge: investigation "+inv+" has a pull request for you" {
		t.Fatalf("a merge: %d rows, %s %q", n, kind, title)
	}
	if err := post(ctx, l.session, "/v1/inbox/"+id+"/done", nil, nil); err != nil {
		t.Fatal(err)
	}
	if n, _, _, _ := rows(b); n != 0 {
		t.Fatalf("done leaves %d open", n)
	}
}
