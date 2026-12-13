package api

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/dbos-inc/dbos-transact-golang/dbos"
	"github.com/jackc/pgx/v5"

	"github.com/asitha-w/pw-town/internal/api/client"
	"github.com/asitha-w/pw-town/internal/flow"
	"github.com/asitha-w/pw-town/internal/know"
)

// A town's knowledge holds work/work-1 from another town (moved, or cloned), with the started line
// of the Work id the same key had there. The new town's work-1 on that key writes its own node,
// work/work-1-2, and leaves the carried one, and the node it links to, byte for byte as they were.
func TestWorkNodeIsItsOwn(t *testing.T) {
	l := startLiveTown(t)
	ctx, pool := context.Background(), l.srv.Pool
	fakeAgents(t, l, map[string]*scene{"own": {}})
	q := "[s:own] is the shop slow"
	sum := sha256.Sum256([]byte("ask/" + q))
	carried := fmt.Sprintf("work_%x_1", sum[:6]) // the id this key's first Work had in a town of before
	if err := l.srv.Core.Know.Write(ctx, pool, know.Who{Writer: flow.Producer, Work: "work-1"}, "carried", func(tx pgx.Tx) error {
		err := know.Apply(ctx, tx, flow.Producer, carried, []client.KnowLine{{Node: "work/work-1", Type: "work", Title: "rotate certificate on edge",
			Links: []client.KnowLink{{Rel: "concerns", To: "system/edge"}}}})
		if err == nil {
			_, err = know.AddEntry(ctx, tx, flow.Producer, "work/work-1", client.KnowEntryIn{Section: "log", Text: "started from ask", Key: "work:" + carried + ":started"})
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}
	files := map[string][]byte{}
	for _, n := range []string{"work/work-1", "system/edge"} {
		b, err := os.ReadFile(filepath.Join(l.dir, "knowledge", n+".md"))
		if err != nil {
			t.Fatal(err)
		}
		files[n] = b
	}

	ref, short := ask(t, l, q)
	if short != "work-1" || ref == carried {
		t.Fatalf("the new Work is %s (%s); the carried one was work-1 (%s)", short, ref, carried)
	}
	if o := awaitWork(t, l, ref); o.Outcome != "answered" {
		t.Fatalf("the Work: %+v", o)
	}
	for n, was := range files {
		if b, _ := os.ReadFile(filepath.Join(l.dir, "knowledge", n+".md")); !bytes.Equal(b, was) {
			t.Fatalf("%s changed:\n%s\nwas:\n%s", n, b, was)
		}
	}
	if node, _ := flow.WorkNode(ctx, pool, ref, short); node != "work/work-1-2" {
		t.Fatalf("the new Work's node: %q", node)
	}
	node := "work/work-1-2"
	d, err := know.Describe(ctx, pool, node)
	if err != nil || d.Node.Fields["stage"] != "done" {
		t.Fatalf("%s: %+v %v", node, d, err)
	}
	if p, err := l.srv.WorkPage(ctx, short); err != nil || p.Node != node || p.Record == nil || p.Record.Node != node {
		t.Fatalf("the Work's page shows node %q: %+v %v", p.Node, p.Record, err)
	}

	// its readable id pruned (upkeep, after limits.history_days): pw again still reads its node first
	sqlExec(t, l.srv, `delete from town.enums where set = 'id' and value = '`+short+`'`)
	if p, err := l.srv.WorkPage(ctx, short); err != nil || p.Work.Ref != ref || p.Node != node {
		t.Fatalf("%s's page once its id is pruned: %s, node %q, %v (the carried Work was %s)", short, p.Work.Ref, p.Node, err, carried)
	}
	again, err := l.srv.Core.Again(ctx, ref, "look at the edge too")
	if err != nil {
		t.Fatal(err)
	}
	ws, err := dbos.ListWorkflows(l.srv.Core.F.Ctx, dbos.WithFilterWorkflowIDs(again))
	var in flow.WorkIn
	if err == nil && len(ws) == 1 {
		b, _ := json.Marshal(ws[0].Input)
		if s, ok := ws[0].Input.(string); ok {
			b = []byte(s)
		}
		json.Unmarshal(b, &in)
	}
	if in.Again == nil || in.Again.Node != node || in.Again.Of != ref {
		t.Fatalf("sent back with %+v, want node %s of %s", in.Again, node, ref)
	}
	awaitWork(t, l, again)
}

// Reading a node is not concerning it: a carried Work that the new Work's goal finds (it shares
// real words) is read first and stays byte for byte as it was; a system it finds gets the answer.
func TestWorkAnswersOnlyWhatItConcerns(t *testing.T) {
	l := startLiveTown(t)
	ctx, pool := context.Background(), l.srv.Pool
	fakeAgents(t, l, map[string]*scene{"read": {}})
	if err := l.srv.Core.Know.Write(ctx, pool, know.Who{Writer: know.Human}, "carried", func(tx pgx.Tx) error {
		return know.Apply(ctx, tx, flow.Producer, "carried", []client.KnowLine{
			{Node: "work/tp-6nh9z8", Type: "work", Title: "shop checkout pods restarting on another cluster"},
			{Node: "system/checkout", Type: "system", Title: "checkout"}})
	}); err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(l.dir, "knowledge", "work", "tp-6nh9z8.md")
	was, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	ref, short := ask(t, l, "[s:read] are the checkout pods ready")
	if o := awaitWork(t, l, ref); o.Outcome != "answered" {
		t.Fatalf("the Work: %+v", o)
	}
	node, _ := flow.WorkNode(ctx, pool, ref, short)
	var read string
	pool.QueryRow(ctx, `select text from knowledge.entries where node_id = $1 and text like 'read first:%'`, node).Scan(&read)
	if !strings.Contains(read, "work/tp-6nh9z8") {
		t.Fatalf("the carried Work was not read first: %q", read)
	}
	if b, _ := os.ReadFile(file); !bytes.Equal(b, was) {
		t.Fatalf("the carried Work changed:\n%s\nwas:\n%s", b, was)
	}
	var answered int
	pool.QueryRow(ctx, `select count(*) from knowledge.entries where node_id = 'system/checkout' and key like 'work:' || $1 || ':%'`, ref).Scan(&answered)
	if answered != 1 {
		t.Fatalf("the system it concerns has %d answer lines", answered)
	}
}

// A playbook matched weakly lends its text, not a record: the Mayor's report on it is not written
// unless it says it fit and a step of the playbook ran. Then its log line is keyed by the Work id.
func TestWeakPlaybookIsNotWritten(t *testing.T) {
	l := startLiveTown(t)
	ctx, pool := context.Background(), l.srv.Pool
	report := func(fit bool) func(string, int) map[string]any {
		return func(string, int) map[string]any {
			return map[string]any{"verdict": "answer", "action": "none", "answer": "dispatched", "evidence": []map[string]string{{"node": "system/shop", "note": "n"}},
				"playbook": map[string]any{"id": "playbook/merge-pair", "worked": true, "fit": fit, "note": "it matched on shared words"}}
		}
	}
	fakeAgents(t, l, map[string]*scene{"weak": {judge: report(true)}, "ran": {judge: report(true), playbook: "playbook/merge-pair"}})
	if err := l.srv.Core.Know.Write(ctx, pool, know.Who{Writer: know.Human}, "a playbook", func(tx pgx.Tx) error {
		_, err := know.Create(ctx, tx, know.Human, client.KnowNew{Type: "playbook", Slug: "merge-pair", Title: "merge the pair and dispatch",
			Fields: map[string]any{"when": "two pull requests of one change are both approved", "goal": "both merged"}})
		return err
	}); err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(l.dir, "knowledge", "playbook", "merge-pair.md")
	was, _ := os.ReadFile(file)
	ref, _ := ask(t, l, "[s:weak] dispatch the pair")
	if o := awaitWork(t, l, ref); o.Outcome != "answered" {
		t.Fatalf("the Work: %+v", o)
	}
	if b, _ := os.ReadFile(file); !bytes.Equal(b, was) {
		t.Fatalf("a weak match was written to:\n%s", b)
	}
	ref, _ = ask(t, l, "[s:ran] dispatch the pair")
	if o := awaitWork(t, l, ref); o.Outcome != "answered" {
		t.Fatalf("the Work: %+v", o)
	}
	var n int
	pool.QueryRow(ctx, `select count(*) from knowledge.entries where node_id = 'playbook/merge-pair' and key = $1`, "inv:"+ref+":playbook:playbook/merge-pair").Scan(&n)
	if n != 1 {
		t.Fatalf("the report of a Work that ran the playbook's step: %d lines keyed by its id", n)
	}
}
