package api

import (
	"bufio"
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/asitha-w/pw-town/internal/api/client"
	"github.com/asitha-w/pw-town/internal/inbox"
	"github.com/asitha-w/pw-town/internal/town"
	"github.com/asitha-w/pw-town/internal/view"
)

// TestTownHallTable: every problem of the catalogue has a row in hallTable, and every problem row
// names a problem of the catalogue.
func TestTownHallTable(t *testing.T) {
	for id := range town.Catalogue {
		if _, ok := hallTable["problem:"+id]; !ok {
			t.Errorf("problem %s has no row in hallTable", id)
		}
	}
	for key := range hallTable {
		if id, ok := strings.CutPrefix(key, "problem:"); ok {
			if _, known := town.Catalogue[id]; !known {
				t.Errorf("hallTable row %s names no problem of the catalogue", key)
			}
		}
	}
}

const (
	hostile1 = `<script>alert(1)</script>`
	hostile2 = `"><img src=x onerror=alert(2)>`
)

// hallServer is a server over a fresh database and a town with a runner that is never seen, an
// connection the signed manifest does not hold (power-pending), and a $1 daily limit.
func hallServer(t *testing.T) (*Server, *client.Client) {
	t.Helper()
	dir, _ := testTown(t)
	pool := dbPool(t)
	s, ts := testServer(t, pool, routes)
	c, err := town.Load(dir)
	if err != nil {
		t.Fatal(err)
	}
	c.Runners[0].ExecutorIDs = []string{"runner-w1"}
	c.Connections = map[string]town.Connection{"kube": {Tool: "kubectl", Context: "kind-x"}}
	c.Limits.TownDayUSD = 1
	s.Town, s.Dir = c, dir
	return s, client.New(ts.URL, callerTokens[Session])
}

func sqlExec(t *testing.T, s *Server, sql ...string) {
	t.Helper()
	for _, q := range sql {
		if _, err := s.Pool.Exec(context.Background(), q); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
}

func getHall(t *testing.T, c *client.Client) client.TownHall {
	t.Helper()
	var th client.TownHall
	if _, err := c.Do(context.Background(), http.MethodGet, "/v1/townhall", nil, &th); err != nil {
		t.Fatal(err)
	}
	return th
}

func TestTownHallSnapshot(t *testing.T) {
	s, c := hallServer(t)
	inboxRow := func(id, kind, addressee, subject, body, created string) string {
		return `insert into town.inbox (id, wait_key, thread_id, kind, addressee, subject, title, body, author, created_at)
			values ('` + id + `', '` + id + `', 'th-health', '` + kind + `', '` + addressee + `', '` + subject + `', 'code title ` + id + `',
			'` + body + `', 'task:ik1.v1.a.1', now() - interval '` + created + `')`
	}
	sqlExec(t, s,
		`insert into town.threads (id, key, title, source, summary, work) values ('th-a', 'k/a', 'pods in shop', 'watch', '`+hostile2+`', 'investigating')`,
		`insert into town.investigations (id, thread_id, started_by, goal) values ('ik1', 'th-a', 'watch:w', 'why')`,
		inboxRow("item-watch", "approval", "overseer", "def:watch/w@2", hostile1, "2 minutes"),
		inboxRow("item-ques", "direction", "session", "task:ik1.v1.a.1", hostile1, "5 minutes"),
		inboxRow("item-plan", "direction", "session", "inv:ik1", "The Mayor wants another round: see the steps", "6 minutes"),
		inboxRow("item-answ", "merge", "session", "inv:ik1", "", "7 minutes"),
		inboxRow("item-runr", "direction", "session", "inv:ik1", "", "8 minutes"),
		inboxRow("item-tell", "tell", "task:ik1.v1.a.1", "task:ik1.v1.a.1", "", "1 minute"), // not for a person
		inboxRow("item-exp1", "direction", "session", "inv:ik1", "", "3 hours"),
		inboxRow("item-exp2", "direction", "session", "inv:ik1", "", "3 days"),
		inboxRow("item-pr", "merge", "session", "inv:ik1", "Merge it: https://github.com/acme/shop/pull/12.\n\nWhy: it fixes the pods.", "9 minutes"),
		`update town.inbox set thread_id = 'th-a' where id = 'item-pr'`,
		`update town.inbox set wf_id = 'wf', message = case id when 'item-plan' then 'plan' when 'item-runr' then 'runner' else 'reply:' || id end
		   where id in ('item-ques', 'item-plan', 'item-runr', 'item-exp1', 'item-exp2')`,
		`update town.inbox set state = 'expired', expires_at = created_at + interval '1 hour' where id like 'item-exp%'`,
		`update town.inbox set command = 'pw watch approve w' where id = 'item-watch'`,
		`insert into town.defs (kind, name, version, by) values ('setting', 'stopped', 1, 'session')`,
		`insert into town.defs (kind, name, version, state, live, by) values ('watch', 'w', 1, 'active', '{"failures": 3, "delay_s": 60}', 'session')`,
		`insert into town.record (kind, name, run, labels, body) values ('watch', 'w', 'r1', '{"run": "tick", "outcome": "failed"}',
		   jsonb_build_object('error', '`+hostile1+`'::text)), ('watch', 'w', 'r2', '{"run": "trial", "version": 2, "outcome": "ok"}', '{}')`,
		`update town.record set measures = '{"findings": 2}' where run = 'r2'`,
		`insert into town.record (kind, name, run, labels, measures) values ('cost', 'worker', 't1', '{"model": "sonnet"}', '{"cost_usd": 1.5}')`,
		`insert into town.tasks (id, kind, queue, token_hash, state, fail_reason, ended_at, expires_at)
		   values ('wk-old', 'step', 'agents', 'x', 'failed', 'claude-auth', now() - interval '1 hour', now())`,
		`insert into town.tasks (id, kind, investigation, step, profile, queue, token_hash, state, progress, expires_at, started_at) values
		   ('ik1.v1.a.1', 'step', 'ik1', 'a', 'worker', 'agents', 'x', 'parked', null, now() + interval '1 hour', now()),
		   ('ik1.v1.b.1', 'step', 'ik1', 'b', 'worker', 'agents', 'x', 'running',
		    '{"turns": 3, "cost_usd": 0.2, "last": "`+strings.ReplaceAll(hostile2, `"`, `\"`)+`", "at": "2020-01-01T00:00:00Z"}', now() + interval '1 hour', now()),
		   ('ik1.mayor.1', 'step', 'ik1', 'mayor', 'mayor', 'agents:staff', 'x', 'running', null, now() + interval '1 hour', now())`,
		`insert into town.tasks (id, kind, investigation, step, profile, queue, token_hash, state, result, expires_at, started_at) values
		   ('ik1.mayor.0', 'step', 'ik1', 'mayor', 'mayor', 'agents:staff', 'x', 'done', '{"verdict": "more", "why": "`+strings.ReplaceAll(hostile2, `"`, `\"`)+`",
		    "steps": [{"id": "c", "do": "agent", "prompt": "look at `+hostile1+`"}, {"id": "d", "do": "agent", "prompt": "list the pods"}]}',
		    now(), now() - interval '1 hour')`,
		`insert into town.defs (kind, name, version, body, doc, state, by) values ('watch', 'w', 2,
		   E'#!/bin/sh\n# pw-watch: w\npw x kubectl get pods -A\necho `+hostile1+`\n',
		   '{"name": "w", "every": 3600000000000, "connections": ["kube"], "output": "threads"}', 'proposed', 'mayor')`,
	)
	th := getHall(t, c)

	want := map[string]string{ // id → key
		"item-watch": "inbox:approval:def/watch",
		"item-ques":  "inbox:direction:question", "item-plan": "inbox:direction:plan", "item-answ": "inbox:merge:answer",
		"item-runr": "inbox:direction:runner", "item-exp1": "expired", "item-pr": "inbox:merge:answer",
		"runner-missing:runner:workers": "problem:runner-missing", "watch-failing:watch:w": "problem:watch-failing",
		"spend-over:limits.town_day_usd": "problem:spend-over", "town-stopped:town": "problem:town-stopped",
		"claude-auth:claude": "problem:claude-auth",
	}
	got := map[string]client.Attention{}
	for _, a := range th.Attention {
		if _, dup := got[a.ID]; dup {
			t.Errorf("%s twice", a.ID)
		}
		got[a.ID] = a
		if want[a.ID] != a.Key {
			t.Errorf("unexpected row %s (%s)", a.ID, a.Key)
		}
		if hallTable[a.Key][0] != a.Severity {
			t.Errorf("%s: severity %s, table %s", a.ID, a.Severity, hallTable[a.Key][0])
		}
		for _, h := range []string{"<script", "onerror", "<img"} {
			if strings.Contains(a.Title, h) || strings.Contains(a.Command, h) {
				t.Errorf("%s: agent text in title or command: %q / %q", a.ID, a.Title, a.Command)
			}
		}
	}
	for id := range want {
		if _, ok := got[id]; !ok {
			t.Errorf("missing %s", id)
		}
	}
	// each row says what it asks in one line and carries the command that answers it: a round to
	// confirm is pw plan ok, what an answer asks is done and then marked so, a merge names its PR
	cmds := map[string]string{"item-watch": "pw watch approve w", "item-ques": `pw reply item-ques "<text>"`, "item-plan": "pw plan ok ik1",
		"item-answ": "pw inbox done item-answ", "item-runr": "pw up", "item-exp1": "", "item-pr": "pw inbox done item-pr",
		"watch-failing:watch:w": "pw watch show w", "town-stopped:town": "pw start"}
	for id, cmd := range cmds {
		if got[id].Command != cmd {
			t.Errorf("%s: command %q, want %q", id, got[id].Command, cmd)
		}
	}
	for id, w := range map[string][4]string{ // short, about, ask, link
		"item-watch": {"item-1", "", "", ""}, "item-ques": {"item-2", "", hostile1, ""}, "item-plan": {"item-3", "", "The Mayor wants another round: see the steps", ""},
		"item-pr": {"item-8", "pods in shop", "Merge it: https://github.com/acme/shop/pull/12.", "https://github.com/acme/shop/pull/12"},
	} {
		if a := got[id]; a.Short != w[0] || a.About != w[1] || a.Ask != w[2] || a.Link != w[3] {
			t.Errorf("%s: short %q about %q ask %q link %q, want %q", id, a.Short, a.About, a.Ask, a.Link, w)
		}
	}
	var x client.IDRef
	if _, err := c.Do(context.Background(), http.MethodGet, "/v1/id/item-8", nil, &x); err != nil || x.Kind != "item" || x.Ref != "item-pr" {
		t.Errorf("item-8: %+v %v", x, err)
	}
	var ids int // one for each row for a person, none for a tell to a worker
	s.Pool.QueryRow(context.Background(), `select count(*) from town.enums where set = 'id' and value like 'item-%'`).Scan(&ids)
	var list []inbox.Row
	if _, err := c.Do(context.Background(), http.MethodGet, "/v1/inbox", nil, &list); err != nil || ids != 8 {
		t.Fatalf("inbox: %v; %d ids", err, ids)
	}
	for _, r := range list {
		if r.ID == "item-pr" && (r.Short != "item-8" || r.About != "pods in shop" || r.Link != got["item-pr"].Link || r.Command != "pw inbox done item-pr") {
			t.Errorf("GET /v1/inbox shows item-pr as %+v", r)
		}
	}
	if st := th.Town.Stop; st == nil || st.By != "session" {
		t.Errorf("the kill switch: %+v", st)
	}
	res := map[string]client.Resident{}
	for _, r := range th.Residents {
		res[r.Name] = r
	}
	if len(th.Residents) != 4 || res["Doctor"].What != "no AI" || res["Doctor"].Last != nil || res["Upkeep"].What != "no AI" ||
		res["Theme filer"].What != s.Town.AgentSettings("theme").Model || res["Theme filer"].When != "when a Thread opens" ||
		res["Mayor"].What != s.Town.AgentSettings("mayor").Model || res["Mayor"].When != "per investigation; 1 running now" {
		t.Errorf("residents %+v", th.Residents)
	}
	if !got["item-watch"].ByOverseer || got["item-ques"].ByOverseer || !got["claude-auth:claude"].ByOverseer {
		t.Errorf("by_overseer: %+v", got)
	}
	if got["item-watch"].Body != hostile1 || got["item-ques"].Body != hostile1 || got["watch-failing:watch:w"].Body != "3 failures in a row: "+hostile1 {
		t.Errorf("bodies are not the data unaltered: %q %q", got["item-watch"].Body, got["watch-failing:watch:w"].Body)
	}
	// what each row is, who asked and what acting does
	for id, w := range map[string][4]string{ // kind, subject, investigation, effect
		"item-watch": {"approval", "def:watch/w@2", "", "more reach"},
		"item-ques":  {"direction", "task:ik1.v1.a.1", "ik1", "reply"}, "item-plan": {"direction", "inv:ik1", "ik1", "reply"},
		"item-answ": {"merge", "inv:ik1", "ik1", "yours to do"}, "item-runr": {"direction", "inv:ik1", "ik1", "repair"},
		"item-exp1":                     {"expired", "inv:ik1", "", "to read"},
		"runner-missing:runner:workers": {"problem", "", "", "repair"}, "claude-auth:claude": {"problem", "", "", "more reach"},
	} {
		if a := got[id]; a.Kind != w[0] || a.Subject != w[1] || a.Investigation != w[2] || a.Effect != w[3] {
			t.Errorf("%s: kind %q subject %q investigation %q effect %q, want %v", id, a.Kind, a.Subject, a.Investigation, a.Effect, w)
		}
	}
	if w := got["item-watch"].What; w == nil || w.Name != "w" || w.Version != 2 || w.Every != "1h" || len(w.Connections) != 1 ||
		len(w.Reads) != 1 || w.Reads[0] != "pw x kubectl get pods -A" || w.Trial != "ok true, 2 findings " || got["item-watch"].Asker != "the Mayor" {
		t.Errorf("the watch's approval: %+v %+v", got["item-watch"], w)
	}
	if w := got["item-plan"].What; w == nil || w.Reason != hostile2 || len(w.Steps) != 2 || w.Steps[0].Text != "look at "+hostile1 ||
		w.Steps[1].Text != "list the pods" || w.Steps[1].State != "proposed" {
		t.Errorf("the proposed round: %+v", w)
	}
	if got["item-ques"].Asker != "worker step ik1.v1.a.1, through the Mayor" || got["item-call"].What != nil {
		t.Errorf("asker %q; a call without its event has no details: %+v", got["item-ques"].Asker, got["item-call"].What)
	}
	last := -1
	for i, a := range th.Attention {
		if r := severityRank[a.Severity]; r < last {
			t.Errorf("row %d (%s, %s) out of severity order", i, a.ID, a.Severity)
		} else {
			last = r
		}
	}
	// counts equal the lengths of their lists
	need := 0
	for _, a := range th.Attention {
		if a.Severity == "blocked" || a.Severity == "broken" {
			need++
		}
	}
	if th.Town.NeedYou != need || th.Town.Threads != 1 || len(th.Threads) != 2 || th.Town.Health != "stopped" || th.Town.Runners < 1 {
		t.Errorf("town line %+v (need %d, threads %d)", th.Town, need, len(th.Threads))
	}
	ag := th.Agents
	rows := map[string]client.AgentRow{}
	for _, r := range ag.Rows {
		rows[r.Task] = r
	}
	if ag.Running != 2 || ag.Waiting != 1 || len(ag.Rows) != 3 {
		t.Errorf("agents %+v", ag)
	}
	if r := rows["ik1.v1.a.1"]; r.State != "parked" || r.WaitingOn != "item-ques" {
		t.Errorf("parked step: %+v", r)
	}
	if r := rows["ik1.v1.b.1"]; r.Last != hostile2 || !r.Quiet || r.Turns != 3 || r.Thread != "th-a" {
		t.Errorf("running step: %+v", r)
	}
	if rows["ik1.mayor.1"].Kind != "mayor" {
		t.Errorf("mayor turn: %+v", rows["ik1.mayor.1"])
	}
	if th.Threads[1].ID != "th-health" || th.Threads[0].Summary != hostile2 {
		t.Errorf("threads %+v", th.Threads)
	}

	// the page renders this snapshot, the agents' text escaped
	page := viewGet(t, s, "/")
	for _, want := range []string{"code title item-watch", "pw watch approve w", "&lt;script&gt;alert(1)&lt;/script&gt;", ">quiet</b>", "Town Health",
		`<b class="sid">item-8</b> pods in shop`, `<a href="https://github.com/acme/shop/pull/12" target="_blank" rel="noopener noreferrer">`,
		`id="town-stopped"`, `<td><b>Theme filer</b></td>`} {
		if !strings.Contains(page, want) {
			t.Errorf("the page lacks %q", want)
		}
	}
	if strings.Contains(page, hostile1) || strings.Contains(page, hostile2) {
		t.Error("the page shows agent text unescaped")
	}
	// and the Thread page of th-a: its investigation's steps and the summary, escaped
	page = viewGet(t, s, "/threads/th-a")
	for _, want := range []string{"Investigation ik1", "ik1.v1.b.1", "&#34;&gt;&lt;img src=x onerror=alert(2)&gt;"} {
		if !strings.Contains(page, want) {
			t.Errorf("the Thread page lacks %q", want)
		}
	}
	if strings.Contains(page, hostile2) {
		t.Error("the Thread page shows agent text unescaped")
	}
}

// viewGet returns the body of path on s's View.
func viewGet(t *testing.T, s *Server, path string) string {
	t.Helper()
	if s.View == nil {
		s.View = view.New(s, "test")
	}
	rec := httptest.NewRecorder()
	s.View.Handler().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "http://127.0.0.1"+path, nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("GET %s: %d\n%s", path, rec.Code, rec.Body)
	}
	return rec.Body.String()
}

func readEvent(t *testing.T, sc *bufio.Scanner) (event, data string) {
	t.Helper()
	for sc.Scan() {
		l := sc.Text()
		switch {
		case strings.HasPrefix(l, "event: "):
			event = l[7:]
		case strings.HasPrefix(l, "data: "):
			data = l[6:]
		case l == "" && event != "":
			return
		}
	}
	t.Fatalf("stream ended: %v", sc.Err())
	return
}

func TestTownHallStream(t *testing.T) {
	s, c := hallServer(t)
	url := c.URL + "/v1/townhall/stream"
	req, _ := http.NewRequest(http.MethodGet, url, nil)
	req.Header.Set("Authorization", "Bearer "+callerTokens[Session])
	req.Header.Set("Origin", "http://evil.example")
	if res, err := http.DefaultClient.Do(req); err != nil || res.StatusCode != http.StatusForbidden {
		t.Fatalf("forged Origin: %v %v", res.StatusCode, err)
	}
	req.Header.Del("Origin")
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	res, err := http.DefaultClient.Do(req.WithContext(ctx))
	if err != nil || res.StatusCode != http.StatusOK {
		t.Fatalf("stream: %v %v", res, err)
	}
	defer res.Body.Close()
	sc := bufio.NewScanner(res.Body)
	if ev, _ := readEvent(t, sc); ev != "hello" {
		t.Fatalf("first event %q", ev)
	}
	start := time.Now()
	if _, err := inbox.Open(ctx, inbox.Pgx(s.Pool), inbox.Item{WaitKey: "k1", Thread: "th-health", Kind: inbox.Direction,
		Subject: "inv:ik9", Addressee: "session", Author: "core"}); err != nil {
		t.Fatal(err)
	}
	ev, data := readEvent(t, sc)
	if ev != "changed" || !strings.Contains(data, `"attention"`) || time.Since(start) > time.Second {
		t.Fatalf("after an inbox row: %s %s in %s", ev, data, time.Since(start))
	}
	found := false
	for _, a := range getHall(t, c).Attention {
		found = found || a.Key == "inbox:direction:answer"
	}
	if !found {
		t.Error("the snapshot after a notice is not rebuilt")
	}
}

// TestViewLocal: with no token, this machine reads the snapshot and its stream from the page's own
// origin; a forged Origin, a write and another host name are refused.
func TestViewLocal(t *testing.T) {
	s, c := hallServer(t)
	s.View = view.New(s, "test")
	try := func(method, path, origin, host string) int {
		req, _ := http.NewRequest(method, c.URL+path, nil)
		if origin != "" {
			req.Header.Set("Origin", origin)
		}
		if host != "" {
			req.Host = host
		}
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		res, err := http.DefaultClient.Do(req.WithContext(ctx))
		if err != nil {
			t.Fatal(err)
		}
		res.Body.Close()
		return res.StatusCode
	}
	if got := try(http.MethodGet, "/v1/townhall", "", ""); got != http.StatusOK {
		t.Errorf("snapshot with no token: %d", got)
	}
	if got := try(http.MethodGet, "/v1/townhall/stream", c.URL, ""); got != http.StatusOK {
		t.Errorf("stream from the page's origin: %d", got)
	}
	for _, x := range []struct{ method, path, origin, host string }{
		{http.MethodGet, "/v1/townhall/stream", "http://evil.example", ""},
		{http.MethodGet, "/v1/townhall", "", "evil.example"},
		{http.MethodPost, "/v1/inbox/item-x/reply", c.URL, ""},
	} {
		if got := try(x.method, x.path, x.origin, x.host); got != http.StatusForbidden && got != http.StatusUnauthorized {
			t.Errorf("%s %s (origin %q, host %q) with no token: %d", x.method, x.path, x.origin, x.host, got)
		}
	}
}

// TestInvestigationsTab: open investigations grouped by whether they wait on you, the
// last ended ones, each step's state from its own table, the current step marked, a proposed
// round shown before it is confirmed.
func TestInvestigationsTab(t *testing.T) {
	s, c := hallServer(t)
	planOf := func(inv, steps string) string {
		return `insert into town.plans (investigation, version, body, written_by) values ('` + inv + `', 1, '{"goal": "g", "steps": [` + steps + `]}', 'mayor')`
	}
	task := func(id, inv, step, state, token, progress string) string {
		return `insert into town.tasks (id, kind, investigation, step, profile, queue, token_hash, state, progress, expires_at, started_at) values ('` +
			id + `', 'step', '` + inv + `', '` + step + `', 'worker', 'agents', '` + token + `', '` + state + `', ` + progress + `, now() + interval '1 hour', now())`
	}
	sqlExec(t, s,
		`insert into town.threads (id, key, title, source, work) values ('th-a', 'k/a', '`+hostile1+`', 'watch', 'investigating'),
		   ('th-b', 'k/b', 'b', 'watch', 'investigating'), ('th-c', 'k/c', 'c', 'watch', 'idle'), ('th-d', 'k/d', 'd', 'watch', 'investigating')`,
		`insert into town.investigations (id, thread_id, started_by, goal, route, rounds, created_at) values
		   ('ik1', 'th-a', 'watch:w', '`+hostile2+`', 'mayor', 1, now() - interval '4 minutes'),
		   ('ik2', 'th-b', 'mayor', 'g2', 'responder', 0, now() - interval '3 minutes'),
		   ('ik4', 'th-d', 'overseer', 'g4', 'mayor', 1, now() - interval '1 minute')`,
		`insert into town.investigations (id, thread_id, started_by, goal, outcome, answer, closed_at, created_at)
		   values ('ik3', 'th-c', 'mayor', 'g3', 'answered', 'x', now(), now() - interval '10 minutes')`,
		planOf("ik1", `{"id": "a", "do": "agent"}, {"id": "b", "do": "agent"}, {"id": "c", "do": "agent"}, {"id": "q", "do": "ask", "question": "which ns?"}, {"id": "e", "do": "agent"}`),
		planOf("ik2", `{"id": "a", "do": "agent"}, {"id": "z", "do": "agent"}`),
		planOf("ik3", `{"id": "a", "do": "agent"}`),
		task("ik1.a.1", "ik1", "a", "done", "x", "null"),
		task("ik1.b.1", "ik1", "b", "running", "x", `'{"last": "`+strings.ReplaceAll(hostile2, `"`, `\"`)+`"}'`),
		task("ik1.mayor.1", "ik1", "mayor", "done", "x", "null"),
		task("ik2.a.1", "ik2", "a", "running", "", "null"),
		`insert into town.inbox (id, wait_key, thread_id, kind, addressee, subject, title, body, author) values
		   ('item-ask', 'ik1:question:1', 'th-a', 'direction', 'session', 'inv:ik1', 't', 'which ns?', 'mayor'),
		   ('item-more', 'ik4:plan:1', 'th-d', 'direction', 'session', 'inv:ik4', 't', 'The Mayor wants another round: more', 'core')`,
		`update town.inbox set message = case id when 'item-more' then 'plan' else 'reply:' || id end where id in ('item-ask', 'item-more')`,
		`insert into town.tasks (id, kind, investigation, step, profile, queue, token_hash, state, result, expires_at) values
		   ('ik4.mayor.1', 'step', 'ik4', 'mayor', 'mayor', 'agents:staff', 'x', 'done',
		    '{"verdict": "more", "why": "w", "steps": [{"id": "n", "do": "agent", "prompt": "next"}]}', now())`,
		`insert into town.record (kind, name, run, labels, measures) values ('cost', 'worker', 'ik1.a.1', '{"model": "sonnet", "investigation": "ik1"}', '{"cost_usd": 0.25}')`,
	)
	invs := map[string]client.InvRow{}
	order := []string{}
	for _, x := range getHall(t, c).Investigations {
		invs[x.ID] = x
		order = append(order, x.ID)
	}
	if strings.Join(order, " ") != "ik4 ik2 ik1 ik3" {
		t.Errorf("order (newest first): %v", order)
	}
	states := func(x client.InvRow) string {
		var out []string
		for _, st := range x.Steps {
			mark := ""
			if st.Current {
				mark = "*"
			}
			out = append(out, st.ID+"="+st.State+mark)
		}
		return strings.Join(out, " ")
	}
	ik1 := invs["ik1"]
	if ik1.Group != "waiting" || len(ik1.Waiting) != 1 || ik1.ThreadTitle != hostile1 || ik1.Goal != hostile2 || ik1.CostUSD != 0.25 ||
		ik1.Round != 1 || ik1.MaxRounds != s.Town.Limits.MaxRounds || ik1.Route != "mayor" {
		t.Errorf("ik1: %+v", ik1)
	}
	if got := states(ik1); got != "a=done b=running* c=pending q=parked* e=pending mayor=done" {
		t.Errorf("ik1 steps: %s", got)
	}
	if ik1.Steps[1].Text != hostile2 {
		t.Errorf("ik1 running step's last line: %+v", ik1.Steps)
	}
	if x := invs["ik2"]; x.Group != "running" || states(x) != "a=queued* z=pending" {
		t.Errorf("ik2: %s %s", x.Group, states(x))
	}
	if x := invs["ik3"]; x.Group != "ended" || x.Outcome != "answered" || states(x) != "a=skipped" {
		t.Errorf("ik3: %s %s", x.Group, states(x))
	}
	if x := invs["ik4"]; x.Group != "waiting" || len(x.Proposed) != 1 || x.Proposed[0].Text != "next" || x.ProposedWhy != "w" || states(x) != "mayor=done" {
		t.Errorf("ik4: %+v", x)
	}

	page := viewGet(t, s, "/")
	for _, want := range []string{`<div id="p-investigations" class="sub">`, `href="#threads"`, "Investigations",
		"wait on you", "ended, the last ten", `class="step current st-running"`} {
		if !strings.Contains(page, want) {
			t.Errorf("the page lacks %q", want)
		}
	}
	if strings.Contains(page, hostile1) || strings.Contains(page, hostile2) {
		t.Error("the page shows agent text unescaped")
	}
}

// Short ids: a task, a watch, a role, a job and an investigation each get one by trigger when their
// row is made, a job its own letter and not a role's; a watch keeps its id over versions; the snapshot carries them and GET /v1/short resolves them.
func TestShortIDs(t *testing.T) {
	s, c := hallServer(t)
	sqlExec(t, s,
		`insert into town.threads (id, key, title, source, work) values ('th-a', 'k/a', 'pods', 'watch', 'investigating')`,
		`insert into town.investigations (id, thread_id, started_by, goal) values ('ik1', 'th-a', 'watch:w', 'why')`,
		`insert into town.tasks (id, kind, investigation, step, profile, queue, token_hash, state, expires_at) values
		   ('ik1.v1.a.1', 'step', 'ik1', 'a', 'worker', 'agents', 'x', 'running', now() + interval '1 hour')`,
		`insert into town.tasks (id, kind, queue, token_hash, expires_at) values ('watch-w-1', 'watch', 'watches', 'x', now())`,
		`insert into town.defs (kind, name, version, doc, state, by, live) values
		   ('watch', 'w', 1, '{"every": 600000000000}', 'retired', 'session', jsonb_build_object('approved_at', now())),
		   ('watch', 'w', 2, '{"every": 600000000000}', 'active', 'session', jsonb_build_object('approved_at', now())),
		   ('role', 'sre', 1, '{}', 'active', 'session', jsonb_build_object('approved_at', now())),
		   ('job', 'budget', 1, '{}', 'proposed', 'session', '{}')`)
	th := getHall(t, c)
	if len(th.Agents.Rows) != 1 || th.Agents.Rows[0].Short != "run-1" {
		t.Fatalf("agents: %+v, want the task as run-1", th.Agents.Rows)
	}
	if len(th.Watches.Next) != 1 || th.Watches.Next[0].Short != "watch-1" {
		t.Fatalf("watches: %+v, want one watch watch-1 over both versions", th.Watches.Next)
	}
	if len(th.Investigations) != 1 || th.Investigations[0].Short != "investigation-1" {
		t.Fatalf("investigations: %+v, want investigation-1", th.Investigations)
	}
	// an agent's task and a watch run are both runs, numbered together
	for id, want := range map[string]string{"run-1": "run ik1.v1.a.1", "RUN-2": "run watch-w-1", "watch-1": "watch w", "investigation-1": "investigation ik1",
		"role-1": "role sre", "job-1": "job budget"} {
		var x client.IDRef
		if _, err := c.Do(context.Background(), http.MethodGet, "/v1/id/"+id, nil, &x); err != nil || x.Kind+" "+x.Ref != want {
			t.Errorf("%s: %+v, err %v; want %s", id, x, err, want)
		}
	}
	for _, id := range []string{"run-99", "run", "A1"} {
		if _, err := c.Do(context.Background(), http.MethodGet, "/v1/id/"+id, nil, nil); err == nil {
			t.Errorf("%s resolved", id)
		}
	}
}
