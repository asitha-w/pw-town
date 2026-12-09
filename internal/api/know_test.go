package api

import (
	"context"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/asitha-w/pw-town/internal/api/client"
	"github.com/asitha-w/pw-town/internal/know"
)

// TestKnowGraph: GET /v1/know/graph walks edges both ways up to depth (1 to 3), returns the
// edges among the nodes it keeps, at most 200 nodes; the Knowledge tab lists nodes by type and
// shows the picked node and its edges as text, its title escaped.
func TestKnowGraph(t *testing.T) {
	t.Parallel()
	pool := dbPool(t)
	ctx := context.Background()
	if err := know.LoadBuiltins(ctx, pool); err != nil {
		t.Fatal(err)
	}
	s, ts := testServer(t, pool, routes)
	m := client.New(ts.URL, callerTokens[Session])
	for _, q := range []string{
		`insert into knowledge.nodes (id, type, title, updated_by) select 'system/' || x, 'system', 'node ' || x, 'human' from unnest(array['a','b','c','d','e']) x`,
		`insert into knowledge.nodes (id, type, title, updated_by, updated_at) values ('work/w-1', 'work', '<script>alert(1)</script>', 'human', now() + interval '1 hour')`,
		`insert into knowledge.edges (src, rel, dst, by) values ('system/a', 'part_of', 'system/b', 'human'), ('system/b', 'part_of', 'system/c', 'human'),
			('system/c', 'part_of', 'system/d', 'human'), ('system/d', 'part_of', 'system/e', 'human'), ('work/w-1', 'about', 'system/a', 'human')`,
	} {
		if _, err := pool.Exec(ctx, q); err != nil {
			t.Fatal(err)
		}
	}
	graph := func(q string) (client.KnowGraph, error) {
		var g client.KnowGraph
		_, err := m.Do(ctx, http.MethodGet, "/v1/know/graph"+q, nil, &g)
		return g, err
	}
	ids := func(g client.KnowGraph) string {
		var out []string
		for _, n := range g.Nodes {
			out = append(out, n.ID)
		}
		slices.Sort(out)
		return strings.Join(out, " ") + fmt.Sprintf(" / %d edges", len(g.Edges))
	}
	for q, want := range map[string]string{
		"?node=system/c":          "system/b system/c system/d / 2 edges", // depth 1 by default, both directions
		"?node=c&depth=2":         "system/a system/b system/c system/d system/e / 4 edges",
		"?node=system/c&depth=3":  "system/a system/b system/c system/d system/e work/w-1 / 5 edges",
		"?node=system/c&depth=99": "system/a system/b system/c system/d system/e work/w-1 / 5 edges", // at most 3
		"":                        "system/a system/b system/c system/d system/e work/w-1 / 5 edges",
	} {
		g, err := graph(q)
		if err != nil || ids(g) != want {
			t.Errorf("%q: %s (%v), want %s", q, ids(g), err, want)
		}
	}
	if g, _ := graph("?node=work/w-1"); g.Nodes[0].Title != "<script>alert(1)</script>" || g.Edges[0] != (client.GraphEdge{Src: "work/w-1", Rel: "about", Dst: "system/a"}) {
		t.Errorf("title or edge: %+v", g)
	}
	if _, err := graph("?node=system/nope"); status(t, err) != http.StatusNotFound {
		t.Errorf("unknown node: %v", err)
	}
	task := client.New(ts.URL, addTask(t, pool, "ik1g2r3.v1.1.1", "step", time.Hour))
	// a watch run reads knowledge and writes none of it
	wt := client.New(ts.URL, addTask(t, pool, "watch-compact-1", "watch", time.Hour))
	if _, err := wt.Do(ctx, http.MethodGet, "/v1/know/graph?about=system/a", nil, nil); err != nil {
		t.Errorf("a watch run reads the graph: %v", err)
	}
	if _, err := wt.Do(ctx, http.MethodPost, "/v1/know/nodes", map[string]string{"type": "system", "slug": "x", "title": "x"}, nil); status(t, err) != http.StatusForbidden {
		t.Errorf("a watch run writing a node: %v, want 403", err)
	}
	if _, err := wt.Do(ctx, http.MethodGet, "/v1/threads", nil, nil); status(t, err) != http.StatusForbidden {
		t.Errorf("a watch run reading Threads: %v, want 403", err)
	}
	if _, err := task.Do(ctx, http.MethodGet, "/v1/know/graph?node=system/a", nil, nil); err != nil {
		t.Errorf("a task reads the graph: %v", err)
	}
	if _, err := pool.Exec(ctx, `insert into knowledge.nodes (id, type, title, updated_by, updated_at)
		select 'system/n-' || i, 'system', 'n', 'human', now() - interval '1 day' from generate_series(1, 250) i`); err != nil {
		t.Fatal(err)
	}
	if g, _ := graph(""); len(g.Nodes) != graphCap || g.Nodes[0].ID != "work/w-1" && !slices.ContainsFunc(g.Nodes, func(n client.GraphNode) bool { return n.ID == "work/w-1" }) {
		t.Errorf("no node: %d nodes, want the %d newest", len(g.Nodes), graphCap)
	}

	p, err := s.KnowledgePage(ctx, "w-1", 2, client.KnowFilter{})
	if err != nil || p.Picked != "work/w-1" || p.Node == nil || len(p.Graph.Nodes) != 3 || len(p.Types) != 2 || p.Types[0].Type != "system" ||
		p.Types[0].Count != 255 || len(p.Types[0].Nodes) != knowPerType || p.Types[1].Nodes[0].ID != "work/w-1" {
		t.Fatalf("knowledge page: %+v %v", p, err)
	}
	if p, _ := s.KnowledgePage(ctx, "system/nope", 1, client.KnowFilter{}); p.Err == "" || p.Node != nil || len(p.Graph.Nodes) != graphCap {
		t.Errorf("an unknown node: %+v", p.Err)
	}
	// the filter: a type, a window of last activity (the 250 are a day old), words, a linked node
	for f, want := range map[client.KnowFilter]int{{Type: "work"}: 1, {Since: "12h"}: 6, {Q: "nothing-like-it"}: 0, {About: "system/a", Type: "work"}: 1} {
		p, err := s.KnowledgePage(ctx, "", 1, f)
		if err != nil || p.Shown != want || len(p.Graph.Nodes) != min(want, graphCap) {
			t.Errorf("filter %+v: %d shown, %d in the graph, want %d (%v)", f, p.Shown, len(p.Graph.Nodes), want, err)
		}
	}
	if p, _ := s.KnowledgePage(ctx, "", 1, client.KnowFilter{Since: "soon"}); p.Err == "" {
		t.Error("a bad window gave no error")
	}
	s.View = nil
	if page := viewGet(t, s, "/?type=work&since=7d"); !strings.Contains(page, `<a href="?node=work%2fw-1&amp;since=7d&amp;type=work#knowledge"`) ||
		!strings.Contains(page, `<a href="/?since=7d&amp;type=work#knowledge" class="on">work</a>`) {
		t.Errorf("the filtered Knowledge tab does not carry its filter: %s", page[strings.Index(page, "kfilter"):][:900])
	}
	page := viewGet(t, s, "/?node=work/w-1")
	for _, want := range []string{`<canvas id="graph" width="900" height="520" data-node="work/w-1" data-depth="1" data-filter="">`,
		"&lt;script&gt;alert(1)&lt;/script&gt;", `<a href="?node=work%2fw-1#knowledge">work/w-1</a> <b>about</b> <a href="?node=system%2fa#knowledge">system/a</a>`,
		"<code>pw know describe work/w-1</code>", "system <span class=\"muted\">(255)</span>"} {
		if !strings.Contains(page, want) {
			t.Errorf("the Knowledge tab lacks %q", want)
		}
	}
	if strings.Contains(page, "<script>alert(1)") {
		t.Error("a node's title unescaped")
	}
}
