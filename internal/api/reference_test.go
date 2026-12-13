package api

import (
	"context"
	"io/fs"
	"net/http"
	"path"
	"strings"
	"testing"

	"github.com/asitha-w/pw-town/assets"
	"github.com/asitha-w/pw-town/internal/town"
)

// The manual's live part: the settings, every town and knowledge table with its columns, the
// knowledge types and the watches.
func TestReference(t *testing.T) {
	s, _ := hallServer(t)
	sqlExec(t, s, `insert into town.defs (kind, name, version, body, doc, state, by) values
		('watch', 'w', 1, '', '{"every": 600000000000, "output": "works", "connections": ["kube"], "respond": "look"}', 'paused', 'session')`)
	r, err := s.Reference(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	cols := map[string]int{}
	for _, tb := range r.Tables {
		cols[tb.Name] = len(tb.Columns)
	}
	if cols["town.connections"] != 14 || cols["town.runners"] != 8 || cols["town.handoffs"] != 9 || cols["knowledge.edges"] != 5 || cols["town.enums"] != 4 || cols["town.record"] != 9 {
		t.Errorf("tables: %v", cols)
	}
	if !strings.Contains(r.Settings, "town_day_usd: 1") || !strings.Contains(r.Settings, "finish_after: 3") {
		t.Errorf("settings: %s", r.Settings)
	}
	if len(r.Watches) != 1 || r.Watches[0].Short != "watch-1" || r.Watches[0].EveryMin != 10 || r.Watches[0].Connections != "kube" || r.Watches[0].Respond != "look" {
		t.Errorf("watches: %+v", r.Watches)
	}
}

// A town starts with every built-in role. A role file becomes the role's next version and retires
// the one before; a plan step may name a live role and takes its connections; an unknown role is refused.
func TestRoles(t *testing.T) {
	s, c := hallServer(t)
	ctx := context.Background()
	if err := LoadRoles(ctx, s.Pool, s.Town); err != nil {
		t.Fatal(err)
	}
	files, _ := fs.Glob(assets.FS, "roles/*.md")
	if len(files) != 3 {
		t.Fatalf("built-in role files: %v; want investigator, pr-author, pr-babysitter", files)
	}
	for _, f := range files { // each built-in role parses and is installed (a role that fails to parse is skipped)
		name := strings.TrimSuffix(path.Base(f), ".md")
		if r := s.Town.Roles[name]; r.Version != 1 || r.Short == "" || r.About == "" || r.Body == "" {
			t.Fatalf("built-in role %s: %+v", name, r)
		}
	}
	file := "# pw-role: onboarder\n# about: Adds what is missing and opens a pull request.\n# connections: kube\n# model: opus\nDo it like the last one.\n"
	var rs []town.Role
	for i := 1; i <= 2; i++ {
		if _, err := c.Do(ctx, http.MethodPut, "/v1/roles", map[string]string{"body": file}, &rs); err != nil {
			t.Fatal(err)
		}
		if r := s.Town.Roles["onboarder"]; r.Version != i || r.Model != "opus" || len(r.Connections) != 1 || r.Body != "Do it like the last one." {
			t.Fatalf("set %d: %+v", i, r)
		}
	}
	var live, all int
	s.Pool.QueryRow(ctx, `select count(*) filter (where state = 'active'), count(*) from town.defs where kind = 'role' and name = 'onboarder'`).Scan(&live, &all)
	if live != 1 || all != 2 {
		t.Fatalf("versions: %d live of %d", live, all)
	}
	for body, want := range map[string]string{"# pw-role: x\nno about": "about", "# pw-role: y\n# about: a\n# connections: nope\nb": "no connection", "# pw-role: worker\n# about: a\nb": "own name"} {
		if _, err := c.Do(ctx, http.MethodPut, "/v1/roles", map[string]string{"body": body}, nil); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%q: got %v, want %q", body, err, want)
		}
	}
	if _, err := c.Do(ctx, http.MethodDelete, "/v1/roles/onboarder", nil, nil); err != nil || len(s.Town.Roles["onboarder"].Name) != 0 {
		t.Fatalf("retire: %v %+v", err, s.Town.Roles)
	}
}

// pw clear removes the work (the Works, their waits, runs and items, what watches saw) and keeps what
// was set up (knowledge, roles, watches); it only counts without yes, and
// does it only while the town is stopped.
func TestClear(t *testing.T) {
	s, c := hallServer(t)
	ctx := context.Background()
	sqlExec(t, s, `insert into town.work (id, key, title, source) values ('work_x_1', 'shop/slow', 't', 'ask')`,
		`select town.issue('run', 'work_x_1.A.1'), town.issue('item', 'work_x_1')`,
		`insert into town.defs (kind, name, version, body, state, live, by) values ('watch', 'w', 1, 'x', 'active', '{"failures": 3, "delay_s": 60}', 'session')`)
	count := func() string {
		var n string
		s.Pool.QueryRow(ctx, `select concat_ws(' ', (select count(*) from town.work), (select count(*) from town.enums where set = 'id' and value ~ '^(work|run|item)-'),
			(select count(*) from town.defs where live ? 'failures'), (select count(*) from town.defs where kind = 'watch'))`).Scan(&n)
		return n
	}
	out := map[string]int64{}
	if _, err := c.Do(ctx, http.MethodPost, "/v1/clear", map[string]bool{"yes": false}, &out); err != nil || out["works"] != 1 || count() != "1 3 1 1" {
		t.Fatalf("a count only: %v %v, left %s", out, err, count())
	}
	if _, err := c.Do(ctx, http.MethodPost, "/v1/clear", map[string]bool{"yes": true}, nil); err == nil || !strings.Contains(err.Error(), "pw stop") {
		t.Fatalf("clear while running: %v", err)
	}
	sqlExec(t, s, `insert into town.defs (kind, name, version, by) values ('setting', 'stopped', 1, 'session')`)
	if _, err := c.Do(ctx, http.MethodPost, "/v1/clear", map[string]bool{"yes": true}, &out); err != nil || count() != "0 0 0 1" {
		t.Fatalf("clear: %v %v, left %s", out, err, count())
	}
}
