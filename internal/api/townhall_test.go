package api

import (
	"cmp"
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/asitha-w/pw-town/internal/api/client"
	"github.com/asitha-w/pw-town/internal/view"
)

// TestTownHallReadsTheModel: the page's readers give what the record holds of the town's model.
// Calls carried, refused (with the rule) and waiting for a remote runner never seen come from the
// broker itself; a citizen Work following its change on a playbook that is only help, its call
// carried under leave, its miss, and a finished Work are written as flow writes them. The Town Hall
// renders them all.
func TestTownHallReadsTheModel(t *testing.T) {
	shortCallWait(t)
	l := farTown(t)
	s, ctx := l.srv, context.Background()
	read := awaitDone(t, l.session, brokerAsk(t, l.session, client.Call{Connection: "kube", Tool: "kubectl", Argv: []string{"get", "pods", "-n", "shop"}}).ID)
	refused := awaitDone(t, l.session, brokerAsk(t, l.session, client.Call{Connection: "kube", Tool: "kubectl", Argv: []string{"annotate", "deploy/web", "x=y", "-n", "shop"}}).ID)
	waiting := brokerAsk(t, l.session, client.Call{Connection: "farkube", Tool: "kubectl", Argv: []string{"get", "pods", "-n", "shop"}})
	if read.State != "done" || refused.State != "refused" || waiting.State != "running" {
		t.Fatalf("calls: %+v\n%+v\n%+v", read, refused, waiting)
	}
	for deadline := time.Now().Add(20 * time.Second); ; time.Sleep(100 * time.Millisecond) { // the core hands it to far
		var n int
		s.Pool.QueryRow(ctx, `select count(*) from town.handoffs where runner = 'far' and state = 'queued'`).Scan(&n)
		if n == 1 {
			break
		} else if time.Now().After(deadline) {
			t.Fatal("no hand-off waits for far")
		}
	}
	help := "matched playbook playbook/bad-tag weakly: its level is not used (not every word of its when is in the goal)"
	sqlExec(t, s, `insert into town.work (id, key, title, theme, source, state) values ('work_c1_1', 'ask/web is down', 'web is down', 'ask', 'ask',
		jsonb_build_object('phase', 'following', 'citizen', 'yes', 'playbook', jsonb_build_object('help', jsonb_build_object('id', 'playbook/bad-tag'), 'why', '`+help+`'),
		'follow', jsonb_build_object('what', 'verify', 'landed', 'changed', 'command', 'kubectl rollout status deploy/web through kube, showing: rolled out')))`,
		`select town.issue('work', 'work_c1_1')`,
		`insert into town.record (kind, name, run, work, labels, body) values ('call', 'citizen', 'work_c1_1.citizen.c2', 'work_c1_1',
			'{"call": "call-x1", "tool": "kubectl", "leave": "item-14", "level": "look", "needs": "finish", "state": "done", "change": "yes", "refused": "no", "connection": "kube", "runner": "local"}',
			'{"tool": "kubectl", "argv": ["set", "image", "deploy/web", "web=web:1.2"], "reason": "the tag does not exist", "exit_code": 0}')`,
		`insert into town.record (kind, name, work, labels, measures) values ('work', 'ask/the tag', 'work_b2_1', '{"outcome": "verified", "closed": "shown", "source": "ask",
			"playbook": "playbook/bad-tag", "version": "e42ac83e284b", "changed": "yes", "citizen": "yes", "pull_request": "acme/shop#12"}', '{"rounds": 1}')`,
		`insert into town.record (kind, name, work, labels) values ('miss', 'came-back', 'work_b2_1', '{"playbook": "playbook/bad-tag", "version": "e42ac83e284b"}')`)

	cs, err := s.Calls(ctx)
	if err != nil || len(cs) != 4 {
		t.Fatalf("calls: %+v %v", cs, err)
	}
	by := map[string]client.CallRow{}
	for _, c := range cs {
		by[c.State+"/"+c.Leave] = c
	}
	if c := by["done/"]; c.Change != "no" || c.Runner != "local" || c.By != "session" || c.Command != "kubectl get pods -n shop" {
		t.Errorf("the read: %+v", c)
	}
	if c := by["refused/"]; c.Change != "yes" || !strings.Contains(c.Rule, "read only (changes: none)") {
		t.Errorf("the refused change: %+v", c)
	}
	if c := by["running/"]; c.Connection != "farkube" || c.Waiting != "waiting for runner far, never seen" {
		t.Errorf("the call waiting for far: %+v", c)
	}
	if c := by["done/item-14"]; c.Work != "work-1" || c.Needs != "finish" || c.Level != "look" || c.Reason != "the tag does not exist" {
		t.Errorf("the change carried under leave: %+v", c)
	}
	ws, err := s.works(ctx, "", nil)
	if err != nil || len(ws) != 1 || !ws[0].Citizen || ws[0].Level == nil || ws[0].Level.Level != "look" || ws[0].Level.Why != help || ws[0].Follow.Command == "" {
		t.Fatalf("the live Work: %+v %v", ws, err)
	}
	fs, err := s.finished(ctx, "", 5)
	if err != nil || len(fs) != 1 || !fs[0].Citizen || !fs[0].Changed || fs[0].Playbook != "playbook/bad-tag" || fs[0].Version != "e42ac83e284b" || fs[0].PullRequest != "acme/shop#12" {
		t.Fatalf("the finished Work: %+v %v", fs, err)
	}
	ref, err := s.Reference(ctx)
	if err != nil || len(ref.Misses) != 1 || ref.Misses[0].Name != "came-back" || ref.Misses[0].Playbook != "playbook/bad-tag" {
		t.Fatalf("misses: %+v %v", ref.Misses, err)
	}
	p, err := s.WorkPage(ctx, "work-1")
	if err != nil || len(p.Calls) != 1 || p.Calls[0].Leave != "item-14" {
		t.Fatalf("the Work page: %+v %v", p.Calls, err)
	}
	rs, err := s.Runners(ctx)
	if err != nil || len(rs) != 3 || rs[2].Name != "far" || rs[2].Seen != nil || rs[2].Waiting != 1 {
		t.Fatalf("runners: %+v %v", rs, err)
	}

	v := view.New(s, "test")
	v.Key = "k"
	h := v.Handler()
	for page, wants := range map[string][]string{
		"/townhall/part/calls":    {"carried <b>under leave item-14</b>", "waiting for runner far, never seen", "<h3>Refused (1)</h3>"},
		"/townhall/part/activity": {"<b>far</b>", "never seen", `<span class="muted">citizen</span>`, help, "rolled out"},
		"/townhall/part/finished": {"verified: the proof was seen", "acme/shop#12"},
		"/work/work-1":            {"<b>A citizen:</b>", "carried <b>under leave item-14</b>"},
		"/":                       {`data-tab="calls"`},
	} {
		req := httptest.NewRequest(http.MethodGet, "http://127.0.0.1:7700"+page, nil)
		req.AddCookie(&http.Cookie{Name: "pw_page_k", Value: "k"})
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		b, _ := io.ReadAll(rec.Result().Body)
		for _, want := range wants {
			if rec.Code != http.StatusOK || !strings.Contains(string(b), want) {
				t.Errorf("%s (%d) lacks %q", page, rec.Code, want)
			}
		}
		if dir := os.Getenv("PW_PAGE_OUT"); dir != "" { // to look at the pages
			os.WriteFile(filepath.Join(dir, cmp.Or(strings.ReplaceAll(strings.Trim(page, "/"), "/", "-"), "townhall")+".html"), b, 0o644)
		}
	}
}
