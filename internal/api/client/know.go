package client

import (
	"context"
	"encoding/json"
	"net/http"
	"net/url"
	"strconv"
	"time"
)

// KnowType is a stored knowledge type: the answer of POST /v1/know/types.
type KnowType struct {
	Name    string          `json:"name"`
	Version int             `json:"version"`
	Schema  json.RawMessage `json:"schema,omitempty"` // in GET /v1/know/types
}

// KnowNode is a knowledge node: GET /v1/know/nodes/{id}, and the answer of a write.
type KnowNode struct {
	ID        string         `json:"id"`
	Type      string         `json:"type"`
	Title     string         `json:"title"`
	State     string         `json:"state"`
	Fields    map[string]any `json:"fields"`
	Version   int            `json:"version"`
	UpdatedAt time.Time      `json:"updated_at"`
	UpdatedBy string         `json:"updated_by"`
}

// KnowNew is the body of POST /v1/know/nodes: it creates <type>/<slug>.
type KnowNew struct {
	Type   string         `json:"type"`
	Slug   string         `json:"slug"`
	Title  string         `json:"title"`
	State  string         `json:"state,omitempty"`
	Fields map[string]any `json:"fields,omitempty"`
}

// KnowPatch is the body of PATCH /v1/know/nodes/{id}. Version is the version the writer read
// (0: unchecked); a field set to null is removed.
type KnowPatch struct {
	Title   *string        `json:"title,omitempty"`
	State   *string        `json:"state,omitempty"`
	Fields  map[string]any `json:"fields,omitempty"`
	Version int            `json:"version,omitempty"`
}

// KnowEntryIn is the body of POST /v1/know/nodes/{id}/entries. Key makes a replay a no-op.
type KnowEntryIn struct {
	Section string     `json:"section"` // decision | context | log
	Text    string     `json:"text"`
	Ref     string     `json:"ref,omitempty"`
	Key     string     `json:"key,omitempty"`
	At      *time.Time `json:"at,omitempty"` // when it happened, for an import; default now; never in the future
}

// KnowEntry is a stored entry; Replayed is set on the answer to a write whose key was stored.
type KnowEntry struct {
	ID       int64     `json:"id"`
	Node     string    `json:"node"`
	Section  string    `json:"section"`
	At       time.Time `json:"at"`
	Text     string    `json:"text"`
	Ref      string    `json:"ref,omitempty"`
	By       string    `json:"by"`
	Key      string    `json:"key,omitempty"`
	Replayed bool      `json:"replayed,omitempty" db:"-"`
}

// KnowEdge is the body of PUT and DELETE /v1/know/edges, and their answer (By, Changed).
type KnowEdge struct {
	Src     string `json:"src"`
	Rel     string `json:"rel"`
	Dst     string `json:"dst"`
	By      string `json:"by,omitempty"`
	Changed bool   `json:"changed"`
}

// KnowDescribe is GET /v1/know/nodes/{id}/describe: the node, its links out and in by relation,
// its latest entries, and Text, the one screen pw know describe prints.
type KnowDescribe struct {
	Node      KnowNode            `json:"node"`
	Out       map[string][]string `json:"out"`
	In        map[string][]string `json:"in"`
	Decisions []KnowEntry         `json:"decisions"`
	Context   []KnowEntry         `json:"context"`
	Log       []KnowEntry         `json:"log"`
	Text      string              `json:"text"`
}

func nodePath(id string) string { return "/v1/know/nodes/" + url.PathEscape(id) }

// KnowGet reads a node by id or short id.
func (c *Client) KnowGet(ctx context.Context, id string) (n KnowNode, err error) {
	_, err = c.Do(ctx, http.MethodGet, nodePath(id), nil, &n)
	return n, err
}

// KnowDescribe reads one screen about a node.
func (c *Client) KnowDescribe(ctx context.Context, id string) (d KnowDescribe, err error) {
	_, err = c.Do(ctx, http.MethodGet, nodePath(id)+"/describe", nil, &d)
	return d, err
}

// KnowEntries reads a node's last n entries of section ("" all; n 0 all), oldest first.
func (c *Client) KnowEntries(ctx context.Context, id, section string, n int) (es []KnowEntry, err error) {
	q := url.Values{"section": {section}, "n": {strconv.Itoa(n)}}
	_, err = c.Do(ctx, http.MethodGet, nodePath(id)+"/entries?"+q.Encode(), nil, &es)
	return es, err
}

// KnowNew creates a node.
func (c *Client) KnowNew(ctx context.Context, in KnowNew) (n KnowNode, err error) {
	_, err = c.Do(ctx, http.MethodPost, "/v1/know/nodes", in, &n)
	return n, err
}

// KnowPatch changes a node's title, state or fields; a stale p.Version is a 409.
func (c *Client) KnowPatch(ctx context.Context, id string, p KnowPatch) (n KnowNode, err error) {
	_, err = c.Do(ctx, http.MethodPatch, nodePath(id), p, &n)
	return n, err
}

// KnowAddEntry appends an entry to a node.
func (c *Client) KnowAddEntry(ctx context.Context, id string, in KnowEntryIn) (e KnowEntry, err error) {
	_, err = c.Do(ctx, http.MethodPost, nodePath(id)+"/entries", in, &e)
	return e, err
}

// KnowLink adds (add) or removes an edge.
func (c *Client) KnowLink(ctx context.Context, e KnowEdge, add bool) (out KnowEdge, err error) {
	m := http.MethodDelete
	if add {
		m = http.MethodPut
	}
	_, err = c.Do(ctx, m, "/v1/know/edges", e, &out)
	return out, err
}

// KnowFind is the query of GET /v1/know/find: words, optional filters and a limit (default 12).
type KnowFind struct {
	Q        string `json:"q"`
	Type     string `json:"type,omitempty"`
	Stage    string `json:"stage,omitempty"`
	Priority int    `json:"priority,omitempty"`
	Limit    int    `json:"limit,omitempty"`
	Since    string `json:"since,omitempty"`  // only nodes active within this window: 24h, 7d, 30d
	Folded   bool   `json:"folded,omitempty"` // also the nodes folded into a digest
}

// KnowHit is one ranked node of a find; Score is the fused reciprocal rank.
type KnowHit struct {
	ID    string    `json:"id"`
	Type  string    `json:"type"`
	Title string    `json:"title"`
	State string    `json:"state"`
	Stage string    `json:"stage,omitempty"`
	Score float64   `json:"score"`
	Last  time.Time `json:"last"` // its newest entry, or its last change
}

// KnowFind ranks nodes for words.
func (c *Client) KnowFind(ctx context.Context, f KnowFind) (hits []KnowHit, err error) {
	q := url.Values{"q": {f.Q}}
	for k, v := range map[string]string{"type": f.Type, "stage": f.Stage, "since": f.Since} {
		if v != "" {
			q.Set(k, v)
		}
	}
	for k, v := range map[string]int{"priority": f.Priority, "limit": f.Limit} {
		if v != 0 {
			q.Set(k, strconv.Itoa(v))
		}
	}
	if f.Folded {
		q.Set("folded", "1")
	}
	_, err = c.Do(ctx, http.MethodGet, "/v1/know/find?"+q.Encode(), nil, &hits)
	return hits, err
}

// KnowLine is one line of a watch with output: knowledge; node and type are
// required. LinksComplete: the producer's edges from or to this node that no line of the run
// reports are removed.
type KnowLine struct {
	Node          string         `json:"node"`
	Type          string         `json:"type"`
	Title         string         `json:"title,omitempty"`
	Fields        map[string]any `json:"fields,omitempty"`
	Links         []KnowLink     `json:"links,omitempty"`
	LinksComplete bool           `json:"links_complete,omitempty"`
	Log           string         `json:"log,omitempty"`
	Key           string         `json:"key,omitempty"`
}

// KnowLink is one edge of a KnowLine: rel from the line's node to To.
type KnowLink struct {
	Rel string `json:"rel"`
	To  string `json:"to"`
}

// KnowGraph is GET /v1/know/graph: nodes within depth links of a node, either direction, and
// the edges among them (or the most recently updated nodes when no node is given). Titles are data.
type KnowGraph struct {
	Nodes []GraphNode `json:"nodes"`
	Edges []GraphEdge `json:"edges"`
}

// GraphNode is a node of KnowGraph.
type GraphNode struct {
	ID    string `json:"id"`
	Type  string `json:"type"`
	Title string `json:"title"`
	Stage string `json:"stage"`
	Last  string `json:"last,omitempty"` // the day of its newest entry, or of its last change
}

// GraphEdge is an edge of KnowGraph.
type GraphEdge struct {
	Src string `json:"src"`
	Rel string `json:"rel"`
	Dst string `json:"dst"`
}

// KnowFilter narrows the Knowledge tab and the graph: words (every one in the title, state or an
// entry), a type, a stage, a window of last activity (24h, 7d, 30d) and a node it is linked to.
type KnowFilter struct {
	Q, Type, Stage, Since, About string
}

// Query is the filter as a URL query to append ("&type=work&since=7d"), "" when nothing is set.
func (f KnowFilter) Query() string {
	q := url.Values{}
	for k, v := range map[string]string{"q": f.Q, "type": f.Type, "stage": f.Stage, "since": f.Since, "about": f.About} {
		if v != "" {
			q.Set(k, v)
		}
	}
	if len(q) == 0 {
		return ""
	}
	return "&" + q.Encode()
}

// KnowPage is the page's Knowledge tab: nodes by type (each type's count and its most recently
// updated nodes), the picked node as pw know describe shows it, and the graph around it.
type KnowPage struct {
	Types  []KnowTypeNodes `json:"types"`
	Node   *KnowDescribe   `json:"node,omitempty"`
	Err    string          `json:"err,omitempty"` // the picked node could not be read
	Depth  int             `json:"depth"`
	Graph  KnowGraph       `json:"graph"`
	Picked string          `json:"picked,omitempty"`
	Filter KnowFilter      `json:"filter"`
	Abouts []string        `json:"abouts"` // the system nodes, for the "about" filter
	Shown  int             `json:"shown"`  // nodes that pass the filter
}

// KnowTypeNodes is one type on the Knowledge tab.
type KnowTypeNodes struct {
	Type  string      `json:"type"`
	Count int         `json:"count"`
	Nodes []GraphNode `json:"nodes"`
}

// KnowIndex is the answer to pw know check and pw know rebuild: the nodes per type, entries and
// links the index holds after it, how many files it read in, and the files that do not validate.
type KnowIndex struct {
	Nodes    map[string]int `json:"nodes"`
	Entries  int            `json:"entries"`
	Edges    int            `json:"edges"`
	Read     int            `json:"read"`
	Problems []KnowProblem  `json:"problems"`
}

// KnowProblem is a file in the knowledge folder the town does not read in, and why.
type KnowProblem struct {
	Path string `json:"path"`
	Why  string `json:"why"`
}
