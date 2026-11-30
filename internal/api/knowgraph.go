package api

// The knowledge graph: GET /v1/know/graph for the View's canvas, and the Knowledge tab.

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	"github.com/asitha-w/pw-town/internal/api/client"
	"github.com/asitha-w/pw-town/internal/know"
)

const (
	graphCap    = 200 // nodes in one graph
	knowPerType = 20  // nodes listed per type on the Knowledge tab
)

// A node folded into a digest never passes: its digest stands for it (pick it to read it).
// passSQL is the CTE of the nodes that pass a KnowFilter ($4 type, $5 stage, $6 seconds of last
// activity, $7 a node it is linked to, $8 words: each ” or 0 for any), with each node's last
// activity: its newest entry, or its last change.
const passSQL = `act as (select n.id, coalesce((select max(e.at) from knowledge.entries e where e.node_id = n.id), n.updated_at) last
		from knowledge.nodes n),
	pass as (select n.id, act.last from knowledge.nodes n join act using (id)
		where ($4 = '' or n.type = $4) and ($5 = '' or n.fields->>'stage' = $5) and n.fields->>'folded_into' is null
		and ($6 = 0 or act.last >= now() - make_interval(secs => $6))
		and ($7 = '' or n.id = $7 or exists (select 1 from knowledge.edges e where e.src = n.id and e.dst = $7 or e.dst = n.id and e.src = $7))
		and ($8 = '' or n.tsv @@ plainto_tsquery('english', $8) or n.title ilike '%' || $8 || '%' or n.id ilike '%' || $8 || '%'
			or exists (select 1 from knowledge.entries e where e.node_id = n.id and e.tsv @@ plainto_tsquery('english', $8))))`

// graphSQL walks knowledge.edges from $1 in both directions up to $2 links (the primary key and
// edges_back index each direction), keeps the nearest $3 nodes that pass the filter (the picked
// node always), and returns them and the edges among them as JSON. With $1 ” it keeps the $3
// most recently active nodes that pass.
const graphSQL = `with recursive walk(id, d) as (
		select id, 0 from knowledge.nodes where id = $1
		union select case when e.src = w.id then e.dst else e.src end, w.d + 1
		from walk w join knowledge.edges e on e.src = w.id or e.dst = w.id where w.d < $2), ` + passSQL + `,
	pick as (select n.id, n.type, n.title, coalesce(n.fields->>'stage', '') stage, to_char(a.last, 'YYYY-MM-DD') last from knowledge.nodes n
		join act a on a.id = n.id left join pass p on p.id = n.id
		left join (select id, min(d) d from walk group by id) w on w.id = n.id
		where (p.id is not null or n.id = $1) and ($1 = '' or w.d is not null) order by w.d nulls last, a.last desc, n.id limit $3)
	select coalesce((select jsonb_agg(jsonb_build_object('id', id, 'type', type, 'title', title, 'stage', stage, 'last', last)) from pick), '[]'),
		coalesce((select jsonb_agg(jsonb_build_object('src', src, 'rel', rel, 'dst', dst) order by src, rel, dst) from knowledge.edges
			where src in (select id from pick) and dst in (select id from pick)), '[]')`

// knowGraph is GET /v1/know/graph?node=<id>&depth=<1..3> and the filter (q, type, stage, since, about).
func (s *Server) knowGraph(w http.ResponseWriter, r *http.Request) {
	s.knowDo(w, r, func(ctx context.Context) (any, error) {
		q := r.URL.Query()
		d, _ := strconv.Atoi(q.Get("depth"))
		return s.KnowGraph(ctx, q.Get("node"), d, KnowFilterOf(q))
	})
}

// KnowFilterOf reads a KnowFilter from a URL query.
func KnowFilterOf(q url.Values) client.KnowFilter {
	return client.KnowFilter{Q: strings.TrimSpace(q.Get("q")), Type: q.Get("type"), Stage: q.Get("stage"), Since: q.Get("since"), About: q.Get("about")}
}

// filterArgs are passSQL's $4 to $8.
func filterArgs(f client.KnowFilter) ([]any, error) {
	since, err := know.Since(f.Since)
	return []any{f.Type, f.Stage, since, f.About, f.Q}, err
}

// KnowGraph is the graph within depth (1 to 3) links of node, or of the most recently active nodes,
// of the nodes that pass f.
func (s *Server) KnowGraph(ctx context.Context, node string, depth int, f client.KnowFilter) (client.KnowGraph, error) {
	g := client.KnowGraph{}
	fa, err := filterArgs(f)
	if err != nil {
		return g, err
	}
	if node != "" {
		id, err := know.Resolve(ctx, s.Pool, node)
		if err != nil {
			return g, err
		}
		node = id
	}
	var nodes, edges []byte
	if err := s.Pool.QueryRow(ctx, graphSQL, append([]any{node, min(max(depth, 1), 3), graphCap}, fa...)...).Scan(&nodes, &edges); err != nil {
		return g, fmt.Errorf("know graph: %w", err)
	}
	json.Unmarshal(nodes, &g.Nodes)
	json.Unmarshal(edges, &g.Edges)
	if node != "" && len(g.Nodes) == 0 {
		return g, fmt.Errorf("%w: no node %s", know.ErrNotFound, node)
	}
	return g, nil
}

// KnowledgePage is the View's Knowledge tab: the nodes that pass the filter by type (the most
// recently active first), the picked node and the graph around it (or of the most recently active
// nodes when none is picked).
func (s *Server) KnowledgePage(ctx context.Context, node string, depth int, f client.KnowFilter) (client.KnowPage, error) {
	p := client.KnowPage{Depth: min(max(depth, 1), 3), Types: []client.KnowTypeNodes{}, Filter: f, Abouts: []string{}}
	fa, err := filterArgs(f)
	if err != nil {
		p.Err, f, p.Filter = err.Error(), client.KnowFilter{}, client.KnowFilter{}
		fa, _ = filterArgs(f)
	}
	per := knowPerType
	if f != (client.KnowFilter{}) {
		per = 100 // a filtered list is what was asked for: show more of it
	}
	rows, err := collect[struct {
		Type  string
		Count int
		client.GraphNode
	}](ctx, s, `with `+passSQL+` select type, n, id, type, title, stage, last from (select n.type, count(*) over (partition by n.type)::int n, n.id, n.title,
		coalesce(n.fields->>'stage', '') stage, to_char(p.last, 'YYYY-MM-DD') last, p.last at, row_number() over (partition by n.type order by p.last desc, n.id) rn
		from knowledge.nodes n join pass p using (id) where $1 = '' and $2 = 0) x where rn <= $3 order by type, at desc, id`, append([]any{"", 0, per}, fa...)...)
	if err != nil {
		return p, err
	}
	for _, r := range rows {
		if len(p.Types) == 0 || p.Types[len(p.Types)-1].Type != r.Type {
			p.Types = append(p.Types, client.KnowTypeNodes{Type: r.Type, Count: r.Count})
			p.Shown += r.Count
		}
		t := &p.Types[len(p.Types)-1]
		t.Nodes = append(t.Nodes, r.GraphNode)
	}
	if err := s.Pool.QueryRow(ctx, `select coalesce(array_agg(id order by id), '{}') from knowledge.nodes where type = 'system'`).Scan(&p.Abouts); err != nil {
		return p, err
	}
	if node != "" {
		if p.Node, err = know.Describe(ctx, s.Pool, node); err != nil {
			p.Err, node = err.Error(), ""
		} else {
			node, p.Picked = p.Node.Node.ID, p.Node.Node.ID
		}
	}
	p.Graph, err = s.KnowGraph(ctx, node, p.Depth, f)
	return p, err
}
