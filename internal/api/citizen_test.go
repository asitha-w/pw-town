package api

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/dbos-inc/dbos-transact-golang/dbos"

	"github.com/asitha-w/pw-town/internal/api/client"
	"github.com/asitha-w/pw-town/internal/flow"
	"github.com/asitha-w/pw-town/internal/know"
	"github.com/asitha-w/pw-town/internal/plan"
	"github.com/asitha-w/pw-town/internal/town"
)

var workGoal = regexp.MustCompile(`(?m)^Work goal: .*$`)

// citizenRunner plays citizens and the Mayor's look by the marks in a Work's goal, and keeps every
// prompt by run. A citizen finishes, asks, waits and calls through the real API with its run's
// token, as a real one does with pw; it reads its ledger from its prompt to decide.
//
//	[read]  reads the pods and finishes.
//	[fix]   reads, restarts web through kp (refused at look) and asks leave; given it, runs the same
//	        command and finishes naming a verify read. The Mayor sends its first result back; a wake
//	        whose ledger says the restart was CARRIED does not run it again.
//	[pr]    a watch's Work: opens pull request 5 and waits for it; once merged, applies through kpp
//	        and waits for its finding to go; then finishes. The Mayor sends its first result back.
//	[stuck] runs until the kill switch cancels it; woken after pw start, finishes.
//	[spend] reports a cost of 2.5 and asks the overseer a question.
//	[idle]  fails every run.
//	[reach] tries what a worker may not: a connection's never list, a namespace it is not held to,
//	        a change above the level, the floor, a knowledge write and starting a Work.
func citizenRunner(t *testing.T, l *liveTown) (*sync.Map, func(work, kind string) int) {
	t.Helper()
	cfg, err := town.Load(l.dir)
	if err != nil {
		t.Fatal(err)
	}
	rtok, _ := town.ReadSecret(l.dir, town.TokenFile("runner"))
	rc := client.New(l.url, rtok)
	seen := &sync.Map{}
	var mu sync.Mutex
	turns := map[string]int{}
	count := func(work, kind string) int {
		mu.Lock()
		defer mu.Unlock()
		turns[work+"/"+kind]++
		return turns[work+"/"+kind]
	}
	step := func(ctx dbos.Context, in flow.StepIn) (flow.StepOut, error) {
		run, _ := dbos.GetWorkflowID(ctx)
		work, _, _ := strings.Cut(run, ".")
		seen.Store(run, in.Prompt)
		goal := goalLine.FindString(in.Prompt)
		if in.Kind == "citizen" {
			goal = workGoal.FindString(in.Prompt)
		}
		if in.Kind == "mayor" {
			if strings.HasPrefix(in.Prompt, "Write the plan") {
				count(work, "plan")
				return flow.StepOut{Outcome: "failed", Reason: "a citizen's Work has no planning turn"}, nil
			}
			n := count(work, "judge")
			if (strings.Contains(goal, "[fix]") || strings.Contains(goal, "[pr]")) && n == 1 {
				seen.Store(work+":records-at-look", records(t, l, `kind = 'work' and work = $1`, work))
				return result(map[string]any{"verdict": "more", "why": "not shown yet", "replies": map[string]string{"citizen": "show me the pods again"}}), nil
			}
			return result(map[string]any{"verdict": "answer", "action": "none", "answer": "done: " + goal, "evidence": []map[string]string{{"node": "system/shop", "note": "n"}},
				"playbook": map[string]string{"none": "test"}}), nil
		}
		wake := count(work, "wake")
		var claim struct {
			Token string `json:"token"`
		}
		if _, err := rc.Do(ctx, "POST", "/v1/runs/"+run+"/claim", map[string]string{"executor": dbos.GetExecutorID(ctx)}, &claim); err != nil {
			return flow.StepOut{Outcome: "failed", Reason: "claim: " + err.Error()}, nil
		}
		os.MkdirAll(filepath.Join(l.dir, town.WorkDir, town.RunFolder(run, claim.Token, "work")), 0o777)
		w := client.New(l.url, claim.Token)
		call := func(conn string, argv ...string) client.Call {
			var c client.Call
			w.Do(ctx, "POST", "/v1/calls", client.Call{Connection: conn, Tool: argv[0], Argv: argv[1:], Reason: "test"}, &c)
			seen.Store(run+":"+conn+":"+strings.Join(argv, " "), c)
			return c
		}
		finish := func(text string, more map[string]any, ev ...string) (flow.StepOut, error) {
			r := map[string]any{"finding": text, "confidence": 0.9, "evidence": []map[string]string{{"node": "system/shop", "note": "n"}}}
			for _, c := range ev {
				r["evidence"] = []map[string]string{{"call": c, "note": "n"}}
			}
			for k, v := range more {
				r[k] = v
			}
			if _, err := w.Do(ctx, "POST", "/v1/runs/self/result", r, nil); err != nil {
				return flow.StepOut{Outcome: "failed", Reason: "result: " + err.Error()}, nil
			}
			return result(r), nil
		}
		park := func(path string, body map[string]any, out flow.StepOut) (flow.StepOut, error) {
			if _, err := w.Do(ctx, "POST", path, body, nil); err != nil {
				return flow.StepOut{Outcome: "failed", Reason: path + ": " + err.Error()}, nil
			}
			return out, nil
		}
		restart := []string{"kubectl", "rollout", "restart", "deploy/web", "-n", "shop"}
		switch {
		case strings.Contains(goal, "[read]"):
			c := call("kube", "kubectl", "get", "pods", "-n", "shop")
			return finish("the pods run", nil, c.ID)
		case strings.Contains(goal, "[fix]"):
			read := call("kube", "kubectl", "get", "pods", "-n", "shop")
			if strings.Contains(in.Prompt, "rollout restart deploy/web -n shop through kp: change, CARRIED") {
				return finish("web runs again; the restart was done before", nil, read.ID)
			}
			c := call("kp", restart...)
			if c.State == "refused" {
				return park("/v1/runs/self/question", map[string]any{"text": "web is stuck; a restart clears it", "notes": "read the pods: web is stuck", "leave": c.ID},
					flow.StepOut{Outcome: "parked", Question: "web is stuck; a restart clears it", Notes: "read the pods: web is stuck", Leave: c.ID})
			}
			return finish("restarted web", map[string]any{"verify": map[string]any{"connection": "kube", "command": []string{"kubectl", "get", "deploy/web", "-n", "shop"},
				"shows": "get deploy/web"}}, c.ID)
		case strings.Contains(goal, "[pr]"):
			switch {
			case strings.Contains(in.Prompt, "The finding went"):
				return finish("applied and the finding went", nil)
			case strings.Contains(in.Prompt, "show me the pods again"):
				return finish("applied, and the pods run", nil, call("kube", "kubectl", "get", "pods", "-n", "shop").ID)
			case strings.Contains(in.Prompt, "Pull request o/shop#5 merged"):
				c := call("kpp", "kubectl", "apply", "-f", "web.yaml", "-n", "shop")
				if c.State != "done" {
					return flow.StepOut{Outcome: "failed", Reason: fmt.Sprintf("apply: %+v", c)}, nil
				}
				return park("/v1/runs/self/wait", map[string]any{"gone": true, "notes": "applied what merged"}, flow.StepOut{Outcome: "parked", Notes: "applied what merged",
					Wait: &flow.WaitFor{Gone: true}})
			}
			c := call("gh", "gh", "pr", "create", "--repo", "o/shop", "--head", "b5", "--base", "main", "--title", "fix", "--body", "fix")
			if c.State != "done" {
				return flow.StepOut{Outcome: "failed", Reason: fmt.Sprintf("pr create: %+v", c)}, nil
			}
			var refused map[string]any
			_, err := w.Do(ctx, "POST", "/v1/runs/self/result", map[string]any{"finding": "x", "confidence": 0.5, "evidence": []map[string]string{{"call": c.ID, "note": "n"}},
				"pull_request": map[string]any{"repo": "o/shop", "number": 5, "after_merge": "apply it"}}, &refused)
			seen.Store(work+":after-merge-refused", err != nil && strings.Contains(err.Error(), "after_merge"))
			pr := &flow.WaitFor{PullRequest: &plan.PullRequest{Repo: "o/shop", Number: 5}}
			return park("/v1/runs/self/wait", map[string]any{"pull_request": map[string]any{"repo": "o/shop", "number": 5}, "notes": "opened o/shop#5"},
				flow.StepOut{Outcome: "parked", Notes: "opened o/shop#5", Wait: pr})
		case strings.Contains(goal, "[stuck]"):
			if wake == 1 {
				return untilCancelled(ctx, run, rc), nil
			}
			return finish("ran after the town started again", nil)
		case strings.Contains(goal, "[spend]"):
			rc.Do(ctx, "POST", "/v1/runs/"+run+"/usage", map[string]any{"model": "m", "cost_usd": 2.5}, nil)
			return park("/v1/runs/self/question", map[string]any{"text": "which one?", "notes": "looked"}, flow.StepOut{Outcome: "parked", Question: "which one?", Notes: "looked"})
		case strings.Contains(goal, "[idle]"):
			return flow.StepOut{Outcome: "failed", Reason: "no-result"}, nil
		case strings.Contains(goal, "[reach]"):
			call("kp", "kubectl", "delete", "pod", "web-1", "-n", "shop")
			call("held", "kubectl", "get", "pods", "-n", "default")
			call("kp", "kubectl", "scale", "deploy/web", "--replicas=2", "-n", "shop")
			call("kube", "kubectl", "config", "view")
			st, _ := w.Do(ctx, "POST", "/v1/know/nodes", client.KnowNew{Type: "system", Slug: "x", Title: "x"}, nil)
			seen.Store(work+":know-write", st)
			st, _ = w.Do(ctx, "POST", "/v1/work", map[string]any{"ask": "more"}, nil)
			seen.Store(work+":work-start", st)
			return finish("tried", nil)
		}
		return finish("nothing to do", nil)
	}
	f, err := flow.Launch(context.Background(), flow.Options{ExecutorID: "citizen-steps", DatabaseURL: l.dbURL,
		Listen: slices.DeleteFunc(flow.QueuesOf(cfg), func(q string) bool { return !strings.HasPrefix(q, "agents") }), Town: cfg,
		Logger: slog.New(slog.DiscardHandler), Register: func(d dbos.Context) { dbos.RegisterWorkflow(d, step, dbos.WithWorkflowName(flow.WfAgent)) }})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(f.Shutdown)
	return seen, func(work, kind string) int {
		mu.Lock()
		defer mu.Unlock()
		return turns[work+"/"+kind]
	}
}

// TestCitizens: a Work run as a citizen (docs/design/citizens.md). It reads and finishes with one
// wake and no planning turn, and its answer is told only after the Mayor's look. Refused a change
// for its level it asks leave and parks; across a core restart the overseer's yes wakes a fresh
// agent, whose ledger says what was refused and given, and which runs the command once; a later wake
// reads it as CARRIED and does not run it again; the Work ends verified by its verify read. A
// watch's citizen waits for its pull request and for its finding to go, and ends verified; its
// outcome counts for its playbook only after the look. The kill switch holds it, the work spend limit
// and two wakes without progress stop it and ask. A citizen reaches no more than a worker.
func TestCitizens(t *testing.T) {
	l := startLiveTown(t, func(c *town.Config) {
		c.Connections = map[string]town.Connection{"kube": {Tool: "kubectl", Context: "kind-x"},
			"kp":   {Tool: "kubectl", Context: "kind-x", Changes: "finish", Never: []string{"kubectl delete"}},
			"kpp":  {Tool: "kubectl", Context: "kind-x", Changes: "propose", Never: []string{"kubectl delete"}},
			"held": {Tool: "kubectl", Context: "kind-x", Changes: "finish", Namespaces: []string{"shop"}},
			"gh":   {Tool: "gh", Changes: "propose"}}
		c.Follow.Every, c.Follow.TellAfter = town.Duration(time.Second), town.Duration(20*time.Second)
		c.Limits.WorkUSD = 2
		c.HITL.QuestionTimeout = town.Duration(time.Minute)
	})
	ctx := context.Background()
	l.srv.Pool.Exec(ctx, `insert into knowledge.nodes (id, type, title, updated_by) values ('system/shop', 'system', 'shop', 'test')`)
	bin := filepath.Dir(l.count)
	os.WriteFile(filepath.Join(bin, "gh"), []byte(`#!/bin/sh
case "$1 $2" in
"pr create") echo "https://github.com/o/shop/pull/5" ;;
"pr view") cat "`+bin+`/pr-$3.json" ;;
*) echo "gh $*" ;;
esac
`), 0o755)
	os.WriteFile(filepath.Join(bin, "pr-5.json"), []byte(`{"state": "OPEN"}`), 0o644)
	seen, turns := citizenRunner(t, l)
	start := func(q string) string {
		var w client.Work
		if err := post(ctx, l.session, "/v1/work", map[string]any{"ask": q, "citizen": true}, &w); err != nil {
			t.Fatal(err)
		}
		return w.Ref
	}
	prompt := func(work string, n int) string {
		p, _ := seen.Load(fmt.Sprintf("%s.citizen.c%d", work, n))
		s, _ := p.(string)
		return s
	}
	ledger := func(work string) string {
		pool := l.srv.Pool
		var short string
		pool.QueryRow(ctx, `select coalesce(town.id_of('work', $1), '')`, work).Scan(&short)
		var text string
		pool.QueryRow(ctx, `select coalesce(string_agg(text, E'\n' order by at, id), '') from knowledge.entries where node_id = $1`, "work/"+short).Scan(&text)
		return text
	}

	t.Run("reads and finishes after the look, with one wake and no plan", func(t *testing.T) {
		id := start("[read] are the pods fine")
		out := awaitWork(t, l, id)
		if out.Outcome != "answered" || turns(id, "wake") != 1 || turns(id, "judge") != 1 || turns(id, "plan") != 0 {
			t.Fatalf("out %+v wakes %d judge %d plan %d", out, turns(id, "wake"), turns(id, "judge"), turns(id, "plan"))
		}
		if records(t, l, `kind = 'work' and work = $1 and labels->>'citizen' = 'yes'`, id) != 1 ||
			records(t, l, `kind = 'call' and work = $1 and name = 'citizen' and labels->>'state' = 'done'`, id) != 1 {
			t.Fatal("the work record is not marked citizen, or its call is not the citizen's")
		}
		if lg := ledger(id); !strings.Contains(lg, "wake 1: kubectl get pods -n shop through kube: read, carried, exit 0") || !strings.Contains(lg, "wake 1 finished: the pods run") {
			t.Fatalf("ledger:\n%s", lg)
		}
	})

	t.Run("a watch's citizen waits for its pull request and its finding, and counts after the look", func(t *testing.T) {
		pool := l.srv.Pool
		if _, err := know.Create(ctx, pool, know.Human, client.KnowNew{Type: "playbook", Slug: "web-drift", Title: "Web drift", State: "Fix it by a pull request.",
			Fields: map[string]any{"goal": "web matches git", "when": "drifted", "steps": []any{map[string]any{"id": "A", "task": "fix it"}, map[string]any{"id": "B", "task": "check"}}}}); err != nil {
			t.Fatal(err)
		}
		if err := know.Review(ctx, pool, "playbook/web-drift", true); err != nil {
			t.Fatal(err)
		}
		outFile := filepath.Join(t.TempDir(), "out")
		os.WriteFile(outFile, []byte(`{"key": "drift/web", "summary": "[pr] web drifted"}`+"\n"), 0o644)
		addWatch(t, l, "drifted", 1, "active", "#!/bin/sh\n# pw-watch: drifted\n# every: 1m\n# connections: gh, kpp, kube\n# citizen: yes\ncat "+outFile+"\n")
		tick(t, l, flow.WatchTickIn{Name: "drifted", Kind: "tick"})
		var id string
		eventually(t, 20*time.Second, "the watch's Work starts", func() bool {
			pool.QueryRow(ctx, `select id from town.work where key = 'drift/web'`).Scan(&id)
			return id != ""
		})
		awaitWait(t, l, id, "Pull request 5 on o/shop")
		if refused, _ := seen.Load(id + ":after-merge-refused"); refused != true {
			t.Fatal("a citizen's after_merge was not refused")
		}
		os.WriteFile(filepath.Join(bin, "pr-5.json"), []byte(`{"state": "MERGED"}`), 0o644)
		eventually(t, 30*time.Second, "the citizen waits for its finding after applying what merged", func() bool {
			return strings.Contains(ledger(id), "waiting for the finding to go")
		})
		os.WriteFile(outFile, nil, 0o644)
		tick(t, l, flow.WatchTickIn{Name: "drifted", Kind: "tick"})
		out := awaitWork(t, l, id)
		if out.Outcome != "verified" || out.Closed != "gone" {
			t.Fatalf("out %+v; ledger:\n%s", out, ledger(id))
		}
		if n, _ := seen.Load(id + ":records-at-look"); n != 0 {
			t.Fatalf("the Work was recorded (%v) before the look answered", n)
		}
		lv, err := flow.Standing(ctx, pool, l.srv.Town, "playbook/web-drift", "")
		if err != nil || lv.Good != 1 {
			t.Fatalf("level %+v %v: the verified Work did not count once", lv, err)
		}
	})

	t.Run("the kill switch holds a citizen, which goes on after pw start", func(t *testing.T) {
		id := start("[stuck] hold me")
		eventually(t, 20*time.Second, "the first wake runs", func() bool { return turns(id, "wake") == 1 })
		if err := post(ctx, l.session, "/v1/stop", map[string]any{}, nil); err != nil {
			t.Fatal(err)
		}
		eventually(t, 30*time.Second, "the Work is held", func() bool { return workState(t, l, id)["phase"] == flow.PhaseHeld })
		if err := post(ctx, l.session, "/v1/start", map[string]any{}, nil); err != nil {
			t.Fatal(err)
		}
		if out := awaitWork(t, l, id); out.Outcome != "answered" || !strings.Contains(prompt(id, 2), "The town was stopped") {
			t.Fatalf("out %+v; wake 2:\n%s", out, prompt(id, 2))
		}
	})

	t.Run("the work spend limit stops a citizen and asks", func(t *testing.T) {
		id := start("[spend] spend it")
		wt := awaitWait(t, l, id, "which one?")
		reply(l, wt.Item, "the first")
		wt = awaitWait(t, l, id, "limits.work_usd")
		reply(l, wt.Item, "stop")
		if out := awaitWork(t, l, id); out.Outcome != "unanswered" || out.Reason != "spend-limit" || turns(id, "wake") != 1 {
			t.Fatalf("out %+v wakes %d", out, turns(id, "wake"))
		}
		if !strings.Contains(ledger(id), "the overseer said: the first") {
			t.Fatalf("the overseer's words are not on the ledger:\n%s", ledger(id))
		}
	})

	t.Run("two wakes without progress stop a citizen and ask", func(t *testing.T) {
		id := start("[idle] do nothing")
		wt := awaitWait(t, l, id, "without progress")
		reply(l, wt.Item, "stop")
		if out := awaitWork(t, l, id); out.Outcome != "unanswered" || out.Reason != "no-progress" || turns(id, "wake") != 2 {
			t.Fatalf("out %+v wakes %d", out, turns(id, "wake"))
		}
	})

	t.Run("a citizen reaches no more than a worker", func(t *testing.T) {
		pool := l.srv.Pool
		id := start("[reach] try everything")
		awaitWork(t, l, id)
		run := id + ".citizen.c1"
		rule := func(conn, argv string) string {
			c, _ := seen.Load(run + ":" + conn + ":" + argv)
			cc, _ := c.(client.Call)
			if cc.State != "refused" {
				t.Errorf("%s %s was carried: %+v", conn, argv, cc)
			}
			return cc.Rule
		}
		for _, x := range []struct{ conn, argv, says string }{
			{"kp", "kubectl delete pod web-1 -n shop", "never"},
			{"held", "kubectl get pods -n default", "namespace"},
			{"kp", "kubectl scale deploy/web --replicas=2 -n shop", "this Work is at look"},
			{"kube", "kubectl config view", "the verb first"},
		} {
			if r := rule(x.conn, x.argv); !strings.Contains(r, x.says) {
				t.Errorf("%s %s: rule %q, want %q", x.conn, x.argv, r, x.says)
			}
		}
		for _, k := range []string{":know-write", ":work-start"} {
			if st, _ := seen.Load(id + k); st != 403 {
				t.Errorf("%s: status %v, want 403", k, st)
			}
		}
		var b []byte
		pool.QueryRow(ctx, `select coalesce(json_agg(distinct name), '[]') from town.record where kind = 'call' and work = $1`, id).Scan(&b)
		var names []string
		json.Unmarshal(b, &names)
		if !slices.Equal(names, []string{"citizen"}) {
			t.Errorf("call records by %v", names)
		}
	})
	t.Run("asks leave, survives a restart, and a fresh agent never repeats the carried change", func(t *testing.T) {
		id := start("[fix] web is stuck")
		wt := awaitWait(t, l, id, "asks leave")
		l.restart(t)
		if err := reply(l, wt.Item, "yes"); err != nil {
			t.Fatal(err)
		}
		out := awaitWork(t, l, id)
		if out.Outcome != "verified" || out.Closed != "shown" {
			t.Fatalf("out %+v; ledger:\n%s", out, ledger(id))
		}
		p2, p3 := prompt(id, 2), prompt(id, 3)
		if !strings.Contains(p2, "refused: a change through kp counts as finish") || !strings.Contains(p2, "Leave given") || !strings.Contains(p2, "replied yes") {
			t.Fatalf("wake 2 was not told what was refused and given:\n%s", p2)
		}
		if !strings.Contains(p3, "CARRIED, exit 0: it happened, never run it again (under leave") || !strings.Contains(p3, "show me the pods again") {
			t.Fatalf("wake 3 was not told the restart was carried:\n%s", p3)
		}
		if n := records(t, l, `kind = 'call' and work = $1 and body->'argv' = '["rollout","restart","deploy/web","-n","shop"]' and labels->>'refused' = 'no'`, id); n != 1 {
			t.Fatalf("the restart was carried %d times", n)
		}
		if records(t, l, `kind = 'unit' and name = 'ask' and work = $1 and labels->>'ask' = 'leave'`, id) != 1 || turns(id, "plan") != 0 {
			t.Fatal("leave was asked more than once, or the Mayor planned")
		}
		if n, _ := seen.Load(id + ":records-at-look"); n != 0 {
			t.Fatalf("the Work was recorded (%v) before the look answered", n)
		}
	})
}
