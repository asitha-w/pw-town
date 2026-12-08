package api

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"github.com/asitha-w/pw-town/internal/api/client"
	"github.com/asitha-w/pw-town/internal/flow"
	"github.com/asitha-w/pw-town/internal/know"
)

// TestInvestigationKnowledge: the worker's prompt carries describe of the investigation's
// nodes; an id with no node is dropped with a work log line, never created; the answer adds one
// log line per node by producer:investigation, idempotently; pw answer --decide adds the
// overseer's answer as a log line and a decision; an investigation with no nodes takes find's.
// The playbook that matches the goal goes to the Mayor in full, for its plan and its verdict, not
// to the worker; what the Mayor's answer says about it is written into the playbook.
func TestInvestigationKnowledge(t *testing.T) {
	l := startLiveTown(t)
	ctx := context.Background()
	pool := l.srv.Pool
	if _, err := know.Create(ctx, pool, know.Human, client.KnowNew{Type: "system", Slug: "shop", Title: "shop",
		State: "checkout cluster; the web config map is edited by hand"}); err != nil {
		t.Fatal(err)
	}
	prompts, mayor := make(chan string, 4), make(chan string, 8)
	startFakeSteps(t, l, func(in flow.StepIn, n int) flow.StepOut {
		if in.Role == "mayor" {
			mayor <- in.Prompt
		}
		switch {
		case in.Role == "mayor" && promptKind(in.Prompt) == ":plan":
			return flow.StepOut{Outcome: "result", Result: json.RawMessage(`{"plan": {"goal": "why is shop slow",
				"steps": [{"id": "A", "do": "agent", "prompt": "look at the pods"}]}}`)}
		case in.Role == "mayor" && strings.Contains(in.Prompt, "--- playbook ---"):
			return result(map[string]any{"verdict": "answer", "answer": "the cache was cold", "evidence": []map[string]string{{"node": "system/shop", "note": "n"}},
				"playbook": map[string]any{"id": "playbook/shop-slow", "worked": false, "note": "the cache restarts by itself now",
					"fields": map[string]any{"limits": "never restart the cache by hand"}}})
		case in.Role == "mayor":
			return result(map[string]any{"verdict": "answer", "answer": "the config map has a typo", "evidence": []map[string]string{{"node": "system/shop", "note": "n"}}})
		}
		prompts <- in.Prompt
		return finding("pods are fine", 0.9)
	})
	threadID := "th-shopslow"
	if _, err := pool.Exec(ctx, `insert into town.threads (id, key, title, source, nodes) values ($1, 'shop/slow', 'why is shop slow', 'overseer',
		'{system/shop,system/ghost}')`, threadID); err != nil {
		t.Fatal(err)
	}
	var out map[string]string
	if err := post(ctx, l.session, "/v1/threads/"+threadID+"/reinvestigate", map[string]string{}, &out); err != nil {
		t.Fatal(err)
	}
	id := out["investigation"]
	if o := awaitInvestigation(t, l.srv.Core.F.Ctx, id); o.Outcome != "answered" {
		t.Fatalf("outcome %+v", o)
	}
	if p := <-prompts; !strings.Contains(p, "--- knowledge ---") || !strings.Contains(p, "the web config map is edited by hand") {
		t.Fatalf("worker prompt lacks the describe text:\n%s", p)
	}
	logs := func(section string) []client.KnowEntry {
		es, err := know.Entries(ctx, pool, "system/shop", section, 0)
		if err != nil {
			t.Fatal(err)
		}
		return es
	}
	if es := logs("log"); len(es) != 1 || es[0].By != flow.Producer || !strings.Contains(es[0].Text, "the config map has a typo") {
		t.Fatalf("log entries %+v", es)
	}
	if err := l.srv.Core.AnswerToKnowledge(ctx, id, "the config map has a typo", "judge", false); err != nil {
		t.Fatal(err)
	}
	if es := logs("log"); len(es) != 1 {
		t.Fatalf("a replayed answer added a line: %+v", es)
	}
	// the Thread's own node holds the answer too and is linked to the system it concerned
	if d, err := know.Describe(ctx, pool, "work/"+threadID); err != nil || !strings.Contains(d.Text, "the config map has a typo") ||
		!slices.Contains(d.Out["concerns"], "system/shop") {
		t.Fatalf("the Thread's own node: %+v %v", d, err)
	}
	if _, err := know.Get(ctx, pool, "system/ghost"); err == nil {
		t.Fatal("a dropped node was created")
	}
	var wl client.WorkLog
	if _, err := l.session.Do(ctx, "GET", "/v1/investigations/"+id, nil, &wl); err != nil {
		t.Fatal(err)
	}
	var line string
	for _, e := range wl.Entries {
		if e.Kind == "knowledge" {
			line = e.Text
		}
	}
	if !strings.Contains(line, "nodes: system/shop") || !strings.Contains(line, "system/ghost") {
		t.Fatalf("work log knowledge line %q", line)
	}
	for range 2 { // the second is a replay
		if err := post(ctx, l.session, "/v1/investigations/"+id+"/answer", map[string]any{"text": "the key is misspelt", "decide": true}, nil); err != nil {
			t.Fatal(err)
		}
	}
	if es, ds := logs("log"), logs("decision"); len(es) != 2 || len(ds) != 1 || ds[0].By != know.Human || ds[0].Text != "the key is misspelt" {
		t.Fatalf("after pw answer --decide: log %+v, decisions %+v", es, ds)
	}

	// No nodes anywhere: the top hits of find on the goal.
	if _, err := pool.Exec(ctx, `update town.threads set seen_at = now() where id = $1`, threadID); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `insert into knowledge.nodes (id, type, title, state, fields, updated_by) values
		('playbook/shop-slow', 'playbook', 'shop is slow after a deploy', 'restart the cache',
		'{"reviewed": true, "steps": [{"id": "A", "role": "investigator", "task": "restart the cache, then check p95", "then": "still slow: ask"}]}', 'human')`); err != nil {
		t.Fatal(err)
	}
	_, id2 := openThread(t, l, "shop/slow2")
	if o := awaitInvestigation(t, l.srv.Core.F.Ctx, id2); o.Outcome != "answered" {
		t.Fatalf("outcome %+v", o)
	}
	var nodes []string
	pool.QueryRow(ctx, `select nodes from town.investigations where id = $1`, id2).Scan(&nodes)
	// the system and the node the first investigation left (work the town did before is found);
	// the playbook is not one of the workers' nodes
	if !slices.Contains(nodes, "system/shop") || !slices.Contains(nodes, "work/"+threadID) || slices.Contains(nodes, "playbook/shop-slow") {
		t.Fatalf("nodes from find: %v", nodes)
	}
	// the Mayor planned and judged with the playbook in full; the worker was not given it
	close(mayor)
	withBook := 0
	for p := range mayor {
		if strings.Contains(p, "--- playbook ---") && strings.Contains(p, "task: restart the cache, then check p95") && strings.Contains(p, "then: still slow: ask") {
			withBook++
		}
	}
	if p := <-prompts; withBook != 2 || strings.Contains(p, "restart the cache") {
		t.Fatalf("%d Mayor turns carried the playbook (want the plan and the verdict); the worker's prompt:\n%s", withBook, p)
	}
	// its answer said the playbook did not hold and corrected it: one log line, the new limit,
	// and it waits for the overseer to read it again
	d, err := know.Describe(ctx, pool, "playbook/shop-slow")
	if err != nil || d.Node.Fields["limits"] != "never restart the cache by hand" || d.Node.Fields["reviewed"] != false ||
		d.Node.UpdatedBy != know.Mayor || len(d.Log) != 1 || !strings.Contains(d.Log[0].Text, "changed in "+id2+": it did not hold. the cache restarts by itself now") {
		t.Fatalf("the playbook after the answer: %+v log %+v %v", d.Node, d.Log, err)
	}
}
