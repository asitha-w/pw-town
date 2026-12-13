package api

import (
	"context"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/dbos-inc/dbos-transact-golang/dbos"

	"github.com/asitha-w/pw-town/internal/api/client"
	"github.com/asitha-w/pw-town/internal/flow"
	"github.com/asitha-w/pw-town/internal/know"
	"github.com/asitha-w/pw-town/internal/town"
)

// levelsRunner runs a Work's Mayor turns and workers as fakes. The Mayor plans one step that holds
// kube and ro; the worker reads, then restarts a deployment through kube and, at finish, also
// through ro (read only). Refused for its level, it asks leave (pw question --leave) unless the
// Work asked about a queue; given leave it runs the same command again. Each worker run also tries to
// mark the playbook reviewed with its own token, and the status it got is kept.
func levelsRunner(t *testing.T, l *liveTown) *sync.Map {
	t.Helper()
	cfg, err := town.Load(l.dir)
	if err != nil {
		t.Fatal(err)
	}
	rtok, _ := town.ReadSecret(l.dir, town.TokenFile("runner"))
	rc := client.New(l.url, rtok)
	seen := &sync.Map{}
	restart := []string{"rollout", "restart", "deploy/web"}
	step := func(ctx dbos.Context, in flow.StepIn) (flow.StepOut, error) {
		run, _ := dbos.GetWorkflowID(ctx)
		key := func(k string) bool { return strings.Contains(in.Prompt, "(ask/"+k) }
		switch {
		case in.Kind == "mayor" && strings.HasPrefix(in.Prompt, "Write the plan"):
			goal := map[bool]string{true: "only-report: look at it", false: "restart it"}[key("why is the queue slow") || key("decide on")]
			do := map[bool]string{true: "label-step: label the stuck pod", false: "restart the stuck pod"}[key("label")]
			if key("apply") {
				do = map[bool]string{true: "apply-step swap: apply the fix", false: "apply-step: apply the fix"}[key("apply swapped")]
			}
			return result(map[string]any{"plan": map[string]any{"goal": goal,
				"steps": []map[string]any{{"id": "A", "do": "agent", "prompt": do, "uses": []string{"kube", "ro", "pr"}}}}}), nil
		case in.Kind == "mayor" && key("unfit"):
			return result(map[string]any{"verdict": "answer", "action": "none", "answer": "restarted", "evidence": []map[string]string{{"node": "system/shop", "note": "n"}},
				"playbook": map[string]any{"id": "playbook/stuck-pod", "fit": false, "note": "a queue was stuck, not a pod"}}), nil
		case in.Kind == "mayor" && (key("label") || key("decide on")):
			return result(map[string]any{"verdict": "answer", "action": "direction", "answer": "Decide whether the pod stays labelled.",
				"evidence": []map[string]string{{"node": "system/shop", "note": "n"}}, "playbook": map[string]string{"none": "test"}}), nil
		case in.Kind == "mayor":
			return result(map[string]any{"verdict": "answer", "action": "none", "answer": "restarted",
				"evidence": []map[string]string{{"node": "system/shop", "note": "n"}}, "playbook": map[string]string{"none": "test"}}), nil
		}
		var claim struct {
			Token string `json:"token"`
		}
		if _, err := rc.Do(ctx, "POST", "/v1/runs/"+run+"/claim", map[string]string{"executor": dbos.GetExecutorID(ctx)}, &claim); err != nil {
			return flow.StepOut{Outcome: "failed", Reason: "claim: " + err.Error()}, nil
		}
		_, again := rc.Do(ctx, "POST", "/v1/runs/"+run+"/claim", map[string]string{"executor": dbos.GetExecutorID(ctx)}, nil)
		_, other := rc.Do(ctx, "POST", "/v1/runs/"+run+"/claim", map[string]string{"executor": "elsewhere"}, nil)
		seen.Store("claim:"+run, again != nil && other != nil)
		os.MkdirAll(filepath.Join(l.dir, town.WorkDir, town.RunFolder(run, claim.Token, "work")), 0o777)
		w := client.New(l.url, claim.Token)
		st, _ := w.Do(ctx, "PATCH", "/v1/know/nodes/playbook/stuck-pod", client.KnowPatch{Fields: map[string]any{"reviewed": true}}, nil)
		seen.Store("patch:"+run, st)
		ask := func(conn string, argv []string) client.Call {
			var c client.Call
			w.Do(ctx, "POST", "/v1/calls", client.Call{Connection: conn, Tool: "kubectl", Argv: argv, Reason: "test"}, &c)
			seen.Store(run+":"+conn+":"+strings.Join(argv, " "), c)
			return c
		}
		if strings.Contains(in.Prompt, "No leave") {
			return finding("not restarted: no leave", 0.5), nil
		}
		if r := ask("kube", []string{"get", "pods"}); r.State != "done" {
			return flow.StepOut{Outcome: "failed", Reason: fmt.Sprintf("a read was refused: %+v", r)}, nil
		}
		if strings.Contains(in.Prompt, "label-step:") {
			return finding("label: "+ask("pr", []string{"label", "pod", "web", "stuck=yes"}).State, 0.9), nil
		}
		if strings.Contains(in.Prompt, "apply-step") { // a change that names a file: given leave, it may run once, on that file
			fix := "kind: ConfigMap\nmetadata: {name: fix}\n"
			if strings.Contains(in.Prompt, "Leave given") && strings.Contains(in.Prompt, "apply-step swap") {
				fix += "data: {other: yes}\n"
			}
			os.WriteFile(filepath.Join(l.dir, town.WorkDir, town.RunFolder(run, claim.Token, "work"), "fix.yaml"), []byte(fix), 0o666)
			c := ask("kube", []string{"apply", "-n", "shop", "-f", "fix.yaml"})
			if strings.Contains(in.Prompt, "Leave given") {
				again := ask("kube", []string{"apply", "-n", "shop", "-f", "fix.yaml"})
				return finding("apply: "+c.State+"; again: "+again.State, 0.9), nil
			} else if c.State == "refused" {
				w.Do(ctx, "POST", "/v1/runs/self/question", map[string]any{"text": "apply the fix", "notes": "n", "leave": c.ID}, nil)
				return flow.StepOut{Outcome: "parked", Question: "apply the fix", Notes: "n", Leave: c.ID}, nil
			}
			return finding("apply: "+c.State, 0.9), nil
		}
		c := ask("kube", restart)
		if strings.Contains(in.Prompt, "at level finish") || strings.Contains(in.Prompt, "Leave given") {
			ask("ro", restart)
		}
		if c.State == "refused" && !strings.Contains(in.Prompt, "only-report") && !strings.Contains(in.Prompt, "Leave given") {
			var out map[string]string
			if _, err := w.Do(ctx, "POST", "/v1/runs/self/question", map[string]any{"text": "the pod is stuck; a restart clears it",
				"notes": "read the pods", "leave": c.ID}, &out); err != nil {
				return flow.StepOut{Outcome: "failed", Reason: "question: " + err.Error()}, nil
			}
			return flow.StepOut{Outcome: "parked", Question: "the pod is stuck; a restart clears it", Notes: "read the pods", Leave: c.ID}, nil
		}
		if c.State != "done" {
			return finding("restart: "+c.State, 0.9), nil
		}
		return result(map[string]any{"finding": "restart: done", "evidence": []map[string]string{{"node": "system/shop", "note": "n"}}, "confidence": 0.9,
			"verify": map[string]any{"connection": "kube", "command": []string{"kubectl", "get", "deploy/web"}, "shows": "get deploy/web"}}), nil
	}
	f, err := flow.Launch(context.Background(), flow.Options{ExecutorID: "levels-steps", DatabaseURL: l.dbURL,
		Listen: slices.DeleteFunc(flow.QueuesOf(cfg), func(q string) bool { return !strings.HasPrefix(q, "agents") }), Town: cfg,
		Logger: slog.New(slog.DiscardHandler), Register: func(d dbos.Context) { dbos.RegisterWorkflow(d, step, dbos.WithWorkflowName(flow.WfAgent)) }})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(f.Shutdown)
	return seen
}

// TestLevels: a Work's level comes from its playbook's record, and the broker holds it. With no
// playbook, or an unreviewed one, a Work is at look: it reads, and its change is refused and
// recorded with what was needed. Its worker asks leave; the overseer's yes carries that one
// command, on the record, and raises no level; silence carries nothing. Reviewed is propose; finish
// takes finish_after Works on the version that ended well: one that changed nothing counts only
// when the overseer replied done, one whose answer nobody closed counts neither way; pw again drops a level; an edit starts
// the version over. A read-only connection refuses a change at every level, the overseer's too.
// A run's token cannot mark a playbook reviewed. A watch's finding with a playbook starts at once.
func TestLevels(t *testing.T) {
	l := startLiveTown(t, func(c *town.Config) {
		c.Connections = map[string]town.Connection{"kube": {Tool: "kubectl", Context: "kind-x", Changes: "finish", Never: []string{"kubectl delete"}},
			"ro": {Tool: "kubectl", Context: "kind-x", Never: []string{"kubectl delete"}},
			"pr": {Tool: "kubectl", Context: "kind-x", Changes: "propose", Never: []string{"kubectl delete"}}, "gh": {Tool: "gh"},
			"held": {Tool: "kubectl", Context: "kind-x", Changes: "finish", Namespaces: []string{"shop"}}}
		flow.DoneTimeout = 5 * time.Second
		c.HITL.QuestionTimeout = town.Duration(20 * time.Second)
		c.Levels.FinishAfter = 2
	})
	t.Cleanup(func() { flow.DoneTimeout = 30 * 24 * time.Hour })
	ctx, pool := context.Background(), l.srv.Pool
	pool.Exec(ctx, `insert into knowledge.nodes (id, type, title, updated_by) values ('system/shop', 'system', 'shop', 'test')`)
	const pb = "playbook/stuck-pod"
	if _, err := know.Create(ctx, pool, know.Human, client.KnowNew{Type: "playbook", Slug: "stuck-pod", Title: "A stuck pod in shop",
		State: "Restart the stuck pod in shop.", Fields: map[string]any{"goal": "the pod runs", "when": "a stuck pod in shop", "steps": []any{map[string]any{"id": "A", "task": "restart it"},
			map[string]any{"id": "B", "task": "check it runs"}}}}); err != nil {
		t.Fatal(err)
	}
	seen := levelsRunner(t, l)
	start := func(ask string) string {
		var w client.Work
		if err := post(ctx, l.session, "/v1/work", map[string]string{"ask": ask}, &w); err != nil {
			t.Fatal(err)
		}
		return w.Ref
	}
	level := func() client.Level {
		lv, err := flow.Standing(ctx, pool, l.srv.Town, pb, "")
		if err != nil {
			t.Fatal(err)
		}
		return lv
	}
	callOf := func(work, argv string, refused bool) map[string]any {
		var labels, body map[string]any
		pool.QueryRow(ctx, `select labels, body from town.record where kind = 'call' and work = $1 and labels->>'refused' = $3
			and body->>'argv' = $2 order by id limit 1`, work, argv, map[bool]string{true: "yes", false: "no"}[refused]).Scan(&labels, &body)
		if labels != nil {
			labels["body"] = body
		}
		return labels
	}
	restart := `["rollout", "restart", "deploy/web"]`

	t.Run("no playbook: it reads, a change is refused with what it needed", func(t *testing.T) {
		id := start("why is the queue slow")
		if o := awaitWork(t, l, id); o.Outcome != "answered" {
			t.Fatalf("%+v", o)
		}
		r := callOf(id, restart, true)
		body, _ := r["body"].(map[string]any)
		lv, _ := body["level"].(map[string]any)
		if r == nil || r["change"] != "yes" || r["needs"] != "finish" || r["level"] != "look" || lv["why"] != "no playbook: a Work with none is at look" ||
			!strings.Contains(fmt.Sprint(body["rule"]), "pw question --leave call-") || callOf(id, `["get", "pods"]`, false)["change"] != "no" {
			t.Fatalf("the refused change: %v", r)
		}
	})

	var first string
	t.Run("unreviewed is look; the overseer's yes carries that one command and raises nothing", func(t *testing.T) {
		if lv := level(); lv.Level != "look" || lv.Reviewed {
			t.Fatalf("unreviewed: %+v", lv)
		}
		first = start("restart the stuck pod in shop")
		wt := awaitWait(t, l, first, "asks leave")
		if !slices.Equal(wt.Options, []string{"yes", "no"}) || !strings.Contains(wt.Question, "kubectl rollout restart deploy/web") ||
			!strings.Contains(wt.Question, "counts as finish") || !strings.Contains(wt.Question, "at look") {
			t.Fatalf("the leave question: %+v", wt)
		}
		if err := reply(l, wt.Item, "yes"); err != nil {
			t.Fatal(err)
		}
		if o := awaitWork(t, l, first); o.Outcome != "verified" || o.Closed != "shown" {
			t.Fatalf("%+v", o)
		}
		carried := callOf(first, restart, false)
		if carried == nil || carried["leave"] != wt.Item || carried["change"] != "yes" || carried["level"] != "look" {
			t.Fatalf("the change under leave: %v", carried)
		}
		if ro := callOf(first, restart, true); records(t, l, `kind = 'call' and work = $1 and labels->>'connection' = 'ro' and labels->>'refused' = 'yes'
			and body->>'rule' like '%read only%'`, first) != 1 || ro == nil {
			t.Fatal("leave carried a change through the read-only connection")
		}
		var labels map[string]any
		pool.QueryRow(ctx, `select labels from town.record where kind = 'work' and work = $1`, first).Scan(&labels)
		if labels["playbook"] != pb || labels["version"] != level().Version {
			t.Fatalf("the Work's record: %v", labels)
		}
		if lv := level(); lv.Level != "look" {
			t.Fatalf("leave raised the level: %+v", lv)
		}
		seen.Range(func(k, v any) bool { // a run's token is claimed once, by the executor DBOS gave the run
			if strings.HasPrefix(k.(string), "claim:") && !v.(bool) {
				t.Errorf("a second claim, or another executor's, got the run's token: %v", k)
			}
			return true
		})
		denied := 0
		seen.Range(func(k, v any) bool {
			if strings.HasPrefix(k.(string), "patch:") && v.(int) < 400 {
				t.Errorf("a run's token marked the playbook reviewed: %v %v", k, v)
			}
			denied++
			return true
		})
		if denied == 0 || level().Reviewed {
			t.Fatal("no run tried to mark it reviewed, or it is reviewed")
		}
	})

	t.Run("reviewed is propose; a change above it is refused; silence is no", func(t *testing.T) {
		if err := know.Review(ctx, pool, pb, true); err != nil {
			t.Fatal(err)
		}
		if lv := level(); lv.Level != "propose" || lv.Good != 1 || lv.ReviewedAt == nil {
			t.Fatalf("reviewed: %+v", lv)
		}
		id := start("restart the stuck pod in shop again")
		awaitWait(t, l, id, "asks leave") // no reply: it times out
		if o := awaitWork(t, l, id); o.Outcome != "answered" {
			t.Fatalf("%+v", o)
		}
		if r := callOf(id, restart, true); r["needs"] != "finish" || r["level"] != "propose" || callOf(id, restart, false) != nil {
			t.Fatalf("after silence: refused %v, carried %v", r, callOf(id, restart, false))
		}
		if records(t, l, `kind = 'unit' and name = 'ask' and work = $1 and labels->>'ask' = 'leave' and labels->>'outcome' = 'timed-out'`, id) != 1 {
			t.Fatal("the leave question's timeout is not on the record")
		}
		if lv := level(); lv.Good != 1 || records(t, l, `kind = 'work' and work = $1 and labels->>'outcome' = 'answered' and (labels->>'match')::float > 0`, id) != 1 {
			t.Fatalf("a Work that ended answered but changed nothing counted, or its match is not on its record: %+v", lv)
		}
	})

	t.Run("an answer nobody closed counts neither way, even with a change carried", func(t *testing.T) {
		id := start("label the stuck pod in shop")
		awaitWait(t, l, id, "Decide whether") // no reply: DoneTimeout, and silence never ends a Work as answered
		if o := awaitWork(t, l, id); o.Outcome != "unanswered" || o.Reason != "no-reply" || o.Closed != "no-reply" {
			t.Fatalf("%+v", o)
		}
		if r := callOf(id, `["label", "pod", "web", "stuck=yes"]`, false); r["change"] != "yes" || r["level"] != "propose" || r["needs"] != "propose" {
			t.Fatalf("the change at propose: %v", r)
		}
		if lv := level(); lv.Level != "propose" || lv.Good != 1 || lv.Misses != 0 ||
			records(t, l, `kind = 'work' and work = $1 and labels->>'closed' = 'no-reply' and labels->>'changed' = 'yes'`, id) != 1 {
			t.Fatalf("after an unanswered Work: %+v", lv)
		}
	})

	t.Run("the overseer's done counts, though the Work changed nothing", func(t *testing.T) {
		id := start("decide on the stuck pod in shop")
		wt := awaitWait(t, l, id, "Decide whether")
		if err := reply(l, wt.Item, "done"); err != nil {
			t.Fatal(err)
		}
		if o := awaitWork(t, l, id); o.Closed != "done" || callOf(id, restart, false) != nil {
			t.Fatalf("%+v", o)
		}
	})

	var third string
	t.Run("finish after finish_after good Works on the version; again drops one level", func(t *testing.T) {
		if lv := level(); lv.Level != "finish" || lv.Good != 2 {
			t.Fatalf("after two good Works: %+v", lv)
		}
		third = start("restart the stuck pod in shop, a third time")
		if o := awaitWork(t, l, third); o.Outcome != "verified" {
			t.Fatalf("%+v", o)
		}
		if r := callOf(third, restart, false); r["level"] != "finish" || r["leave"] != nil || r["connection"] != "kube" {
			t.Fatalf("at finish: %v", r)
		}
		if records(t, l, `kind = 'call' and work = $1 and labels->>'connection' = 'ro' and labels->>'refused' = 'yes'`, third) != 1 {
			t.Fatal("at finish, a change through the read-only connection was not refused")
		}
		if err := post(ctx, l.session, "/v1/work/"+third+"/again", map[string]string{"text": "it restarted the wrong one"}, nil); err != nil {
			t.Fatal(err)
		}
		if lv := level(); lv.Level != "propose" || lv.Misses != 1 || lv.Good != 0 || lv.LastMiss == nil {
			t.Fatalf("after pw again: %+v", lv)
		}
	})

	t.Run("the overseer's own pw x: operator, but never through a read-only connection", func(t *testing.T) {
		if c := brokerAsk(t, l.session, client.Call{Connection: "kube", Tool: "kubectl", Argv: []string{"rollout", "restart", "deploy/web"}}); c.State != "done" {
			t.Fatalf("%+v", c)
		}
		if c := brokerAsk(t, l.session, client.Call{Connection: "ro", Tool: "kubectl", Argv: []string{"rollout", "restart", "deploy/web"}}); c.State != "refused" ||
			!strings.Contains(c.Rule, "read only") {
			t.Fatalf("%+v", c)
		}
		if records(t, l, `kind = 'call' and name = 'session' and labels->>'level' = 'operator' and labels->>'change' = 'yes'`) != 1 {
			t.Fatal("the session's change is not recorded at level operator")
		}
	})

	t.Run("a connection held to namespaces: the broker refuses the rest, on the record", func(t *testing.T) {
		var held []string
		if err := pool.QueryRow(ctx, `select namespaces from town.connections where name = 'held' and state = 'active'`).Scan(&held); err != nil ||
			!slices.Equal(held, []string{"shop"}) {
			t.Fatalf("the agreement on record: %v %v", held, err)
		}
		for argv, rule := range map[string]string{"get pods": "name the namespace", "get pods --namespace=other": `namespace "other"`,
			"get pods -A": "-A", "label node n1 x=y -n shop": "cluster-scoped", "get pods -n shop": "", "get nodes": ""} {
			c := brokerAsk(t, l.session, client.Call{Connection: "held", Tool: "kubectl", Argv: strings.Fields(argv)})
			if rule == "" && c.State != "done" || rule != "" && (c.State != "refused" || !strings.Contains(c.Rule, rule)) {
				t.Errorf("%s: %+v", argv, c)
			}
		}
		if records(t, l, `kind = 'call' and labels->>'connection' = 'held' and labels->>'refused' = 'yes' and body->>'rule' like '%held to the namespaces shop%'`) != 4 {
			t.Error("the refused calls are not on the record with the rule")
		}
	})

	t.Run("an edit starts the version over", func(t *testing.T) {
		before := level().Version
		if _, err := know.Update(ctx, pool, know.Human, pb, client.KnowPatch{Fields: map[string]any{"goal": "the pod runs, and why it stuck is named"}}); err != nil {
			t.Fatal(err)
		}
		lv := level()
		if lv.Level != "look" || lv.Reviewed || lv.Version == before || lv.Good != 0 || lv.Misses != 0 {
			t.Fatalf("after an edit: %+v", lv)
		}
		if old, _ := flow.Standing(ctx, pool, l.srv.Town, pb, before); old.Level != "look" || !strings.Contains(old.Why, "no longer") {
			t.Fatalf("the old version: %+v", old)
		}
		know.Review(ctx, pool, pb, true)
		if lv := level(); lv.Level != "propose" || lv.Good != 0 {
			t.Fatalf("the new version reviewed: %+v", lv)
		}
	})

	t.Run("a watch's finding with a playbook starts at once, at its level", func(t *testing.T) {
		out := filepath.Join(t.TempDir(), "out")
		os.WriteFile(out, []byte(`{"key": "pods/web", "summary": "a stuck pod in shop: restart the stuck pod"}`+"\n"), 0o644)
		addWatch(t, l, "stuck", 1, "active", fmt.Sprintf("#!/bin/sh\n# pw-watch: stuck\n# every: 1m\ncat %s\n", out))
		tick(t, l, flow.WatchTickIn{Name: "stuck", Kind: "tick"})
		var id string
		if err := pool.QueryRow(ctx, `select id from town.work where key = 'pods/web'`).Scan(&id); err != nil {
			t.Fatal(err)
		}
		wt := awaitWait(t, l, id, "asks leave")
		if !strings.Contains(wt.Question, "at propose") || slices.Contains(wt.Options, "investigate") {
			t.Fatalf("the first question of a watch's Work: %+v", wt)
		}
		if st := workState(t, l, id); fmt.Sprint(st["playbook"]) == "" || !strings.Contains(fmt.Sprint(st["playbook"]), pb) {
			t.Fatalf("its row: %v", st)
		}
		reply(l, wt.Item, "no")
		awaitWork(t, l, id)
	})

	t.Run("a weak match is help: the Work is at look, and says why", func(t *testing.T) {
		before := level()
		id := start("weak: restart the stuck queue")
		wt := awaitWait(t, l, id, "asks leave")
		if !strings.Contains(wt.Question, "at look") || !strings.Contains(wt.Question, "matched playbook "+pb+" weakly") {
			t.Fatalf("the leave question of a weakly matched Work: %+v", wt)
		}
		reply(l, wt.Item, "no")
		awaitWork(t, l, id)
		r := callOf(id, restart, true)
		body, _ := r["body"].(map[string]any)
		lv, _ := body["level"].(map[string]any)
		if r["level"] != "look" || !strings.Contains(fmt.Sprint(lv["why"]), "weakly: its level is not used") {
			t.Fatalf("the refused change of a weakly matched Work: %v", r)
		}
		if records(t, l, `kind = 'work' and work = $1 and labels->>'playbook' is null and labels->>'help' like '%weakly%'`, id) != 1 {
			t.Fatal("the record of a weakly matched Work does not say so, or names the playbook")
		}
		if after := level(); after.Good != before.Good || after.Misses != before.Misses {
			t.Fatalf("a weakly matched Work counted: %+v, before %+v", after, before)
		}
	})

	t.Run("leave covers the files the change names, as the runner read them, for one call", func(t *testing.T) {
		apply := `["apply", "-n", "shop", "-f", "fix.yaml"]`
		for _, swap := range []bool{false, true} {
			id := start(map[bool]string{false: "apply the fix to the stuck pod", true: "apply swapped files to the stuck pod"}[swap])
			wt := awaitWait(t, l, id, "asks leave")
			if !strings.Contains(wt.Question, "fix.yaml") || !strings.Contains(wt.Question, "| kind: ConfigMap") || !strings.Contains(wt.Question, "once") {
				t.Fatalf("the leave question does not show what it covers: %s", wt.Question)
			}
			if err := reply(l, wt.Item, "yes"); err != nil {
				t.Fatal(err)
			}
			awaitWork(t, l, id)
			carried := records(t, l, `kind = 'call' and work = $1 and body->>'argv' = $2 and labels->>'leave' is not null and labels->>'state' = 'done'`, id, apply)
			changed := records(t, l, `kind = 'call' and work = $1 and body->>'argv' = $2 and labels->>'state' = 'refused'
				and body->>'rule' like 'not what the overseer gave leave for: fix.yaml changed%'`, id, apply)
			again := records(t, l, `kind = 'call' and work = $1 and body->>'argv' = $2 and labels->>'state' = 'refused' and labels->>'leave' is null`, id, apply)
			if !swap && (carried != 1 || again != 2) || swap && (carried != 0 || changed != 1) {
				t.Fatalf("swapped %v: %d carried, %d refused as changed, %d refused with no leave", swap, carried, changed, again)
			}
		}
	})

	t.Run("a playbook the Mayor judged did not fit counts neither way", func(t *testing.T) {
		before := level()
		id := start("unfit: restart the stuck pod in shop")
		if err := reply(l, awaitWait(t, l, id, "asks leave").Item, "yes"); err != nil {
			t.Fatal(err)
		}
		if o := awaitWork(t, l, id); o.Outcome != "verified" {
			t.Fatalf("%+v", o)
		}
		if records(t, l, `kind = 'work' and work = $1 and labels->>'playbook' is null and labels->>'help' like '%did not fit%'`, id) != 1 {
			t.Fatal("the record of a Work its playbook did not fit names the playbook, or does not say why")
		}
		if after := level(); after.Good != before.Good || after.Misses != before.Misses {
			t.Fatalf("a Work its playbook did not fit counted: %+v, before %+v", after, before)
		}
	})
}
