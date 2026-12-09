package api

import (
	"context"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/dbos-inc/dbos-transact-golang/dbos"
	"github.com/jackc/pgx/v5"

	"github.com/asitha-w/pw-town/internal/api/client"
	"github.com/asitha-w/pw-town/internal/flow"
)

var reThemeLine = regexp.MustCompile(`(?m)^- (th-[a-z0-9-]+): (.*)$`)

// The theme workflow: a thread an alert opens is filed by the theme agent; a theme in use is
// offered to the next run and taken; a run that fails files nothing, and its thread goes with the
// next run; the overseer's own theme is never changed; pw themes sort files every open thread
// without one; the town's own threads are Town without a model.
func TestThemes(t *testing.T) {
	l := startLiveTown(t)
	ctx := context.Background()
	db := l.srv.Pool
	if _, err := db.Exec(ctx, `insert into town.defs (kind, name, version, doc, live, by) values ('runner', 'runner-t', 1,
		'{"name": "workers", "place": "docker", "serves": ["agents:staff"]}', jsonb_build_object('seen', now() + interval '1 hour'), 'workers')`); err != nil {
		t.Fatal(err)
	}
	var mu sync.Mutex
	var prompts []string
	fail := true
	startFakeSteps(t, l, func(in flow.StepIn, n int) flow.StepOut {
		switch in.Kind {
		case "mayor":
			return result(map[string]any{"verdict": "answer", "answer": "fine", "evidence": []map[string]string{{"node": "system/shop", "note": "n"}}})
		case "worker":
			return finding("fine", 0.9)
		}
		mu.Lock()
		defer mu.Unlock()
		prompts = append(prompts, in.Prompt)
		if in.Settings.Model != "haiku" || in.Profile != "theme" {
			t.Errorf("theme run as %s on %s", in.Profile, in.Settings.Model)
		}
		if fail {
			return flow.StepOut{Outcome: "failed", Reason: "no-result"}
		}
		themes := map[string]string{"th-mine": "Something else"} // the overseer's thread: never taken
		for _, m := range reThemeLine.FindAllStringSubmatch(in.Prompt, -1) {
			themes[m[1]] = "Valkey cleanup"
			if strings.Contains(m[2], "ingress") {
				themes[m[1]] = "Ingress errors"
			}
		}
		return result(map[string]any{"themes": themes})
	})
	alert := func(key, title string) (string, string) {
		t.Helper()
		var sent string
		if err := pgx.BeginFunc(ctx, db, func(tx pgx.Tx) (err error) {
			sent, err = l.srv.Core.Send(tx, flow.Signal{Kind: flow.SigAlert, Key: key, Title: title})
			return err
		}); err != nil {
			t.Fatal(err)
		}
		if _, err := l.srv.Core.Await(sent); err != nil && !strings.Contains(err.Error(), "running") {
			t.Fatal(err)
		}
		var id string
		db.QueryRow(ctx, `select id from town.threads where key = $1`, key).Scan(&id)
		return id, sent + ".theme"
	}
	await := func(wf string) flow.ThemeOut {
		t.Helper()
		h, err := dbos.RetrieveWorkflow[flow.ThemeOut](l.srv.Core.F.Ctx, wf)
		if err != nil {
			t.Fatal(err)
		}
		out, err := h.GetResult(dbos.WithHandleTimeout(60 * time.Second))
		if err != nil {
			t.Fatal(err)
		}
		return out
	}
	theme := func(id string) string {
		var th, by string
		db.QueryRow(ctx, `select coalesce(theme, ''), coalesce(theme_by, '') from town.threads where id = $1`, id).Scan(&th, &by)
		return th + "/" + by
	}

	// a failed run files nothing: the thread stays without a theme
	a, wf := alert("valkey/pr-1", "valkey: drop the old cluster")
	if out := await(wf); out.Asked != 1 || out.Filed != 0 || theme(a) != "/" {
		t.Fatalf("failed run: %+v, theme %q", out, theme(a))
	}
	// the overseer files a thread by hand
	if _, err := db.Exec(ctx, `insert into town.threads (id, key, title, source) values ('th-mine', 'ask/mine', 'my own', 'overseer')`); err != nil {
		t.Fatal(err)
	}
	if err := post(ctx, l.session, "/v1/threads/th-mine/theme", map[string]string{"theme": "Mine"}, nil); err != nil {
		t.Fatal(err)
	}
	// the next thread that opens takes the unfiled one along
	mu.Lock()
	fail = false
	mu.Unlock()
	b, wf := alert("valkey/pr-2", "valkey: move the cache")
	if out := await(wf); out.Filed != 2 || theme(a) != "Valkey cleanup/model" || theme(b) != "Valkey cleanup/model" || theme("th-mine") != "Mine/overseer" {
		t.Fatalf("filed %+v: a %q, b %q, mine %q", out, theme(a), theme(b), theme("th-mine"))
	}
	// the theme in use is offered to the next run
	c, wf := alert("ingress/502", "ingress 502s on shop")
	await(wf)
	if p := prompts[len(prompts)-1]; !strings.Contains(p, "- Valkey cleanup: ") || !strings.Contains(p, "- Mine: ") || strings.Contains(p, "th-mine") {
		t.Fatalf("the themes in use are not offered as they should be:\n%s", p)
	}
	if theme(c) != "Ingress errors/model" {
		t.Fatalf("c: %q", theme(c))
	}
	// the town's own threads are Town
	if theme("th-health") != "Town/town" {
		t.Fatalf("Town Health: %q", theme("th-health"))
	}
	// pw themes sort files every open thread without a theme
	if _, err := db.Exec(ctx, `insert into town.threads (id, key, title, source) values ('th-s1', 'k/1', 'valkey a', 'overseer'),
		('th-s2', 'k/2', 'ingress b', 'overseer'), ('th-s3', 'k/3', 'gone', 'overseer');
		update town.threads set gone_at = now(), seen_at = now() where id = 'th-s3'`); err != nil {
		t.Fatal(err)
	}
	var sorted struct {
		Workflow string
		Threads  int
	}
	if err := post(ctx, l.session, "/v1/themes/sort", nil, &sorted); err != nil || sorted.Threads != 2 {
		t.Fatalf("sort: %+v %v", sorted, err)
	}
	if out := await(sorted.Workflow); out.Filed != 2 || theme("th-s1") != "Valkey cleanup/model" || theme("th-s2") != "Ingress errors/model" || theme("th-s3") != "/" {
		t.Fatalf("sort: %+v, %q %q %q", out, theme("th-s1"), theme("th-s2"), theme("th-s3"))
	}
	// a rename is the overseer's
	if err := post(ctx, l.session, "/v1/themes/rename", map[string]string{"from": "Valkey cleanup", "to": "Valkey"}, nil); err != nil || theme(a) != "Valkey/overseer" {
		t.Fatalf("rename: %v, %q", err, theme(a))
	}
	// the snapshot groups them
	th, err := l.srv.buildHall(ctx)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, g := range client.Themes(slices.DeleteFunc(th.Threads, func(r client.ThreadRow) bool { return r.Standing })) {
		names = append(names, fmt.Sprintf("%s %d", g.Theme, len(g.Threads)))
	}
	if strings.Join(names, ",") != "Valkey 3,Ingress errors 2,Mine 1" {
		t.Fatalf("groups %v", names)
	}
}
