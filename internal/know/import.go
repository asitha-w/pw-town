package know

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"time"

	"gopkg.in/yaml.v3"

	"github.com/asitha-w/pw-town/internal/api/client"
)

// cairnEdges are the frontmatter arrays that are edges: the relation and the type it points at.
var cairnEdges = []struct{ key, rel, to string }{
	{"systems", "concerns", "system"}, {"people", "involves", "person"}, {"blocked_by", "blocked_by", "work"}}

// BodyField is the field that keeps a node's Markdown body: what is not a section of entries.
const BodyField = "body"

// A Parsed node is one file of a bundle: what import writes.
type Parsed struct {
	ID, Type, Title, State string
	Fields                 map[string]any
	Edges                  []client.KnowEdge // in the file's order
	Entries                []client.KnowEntryIn
}

var dated = regexp.MustCompile(`^- (\d{4}-\d{2}-\d{2}) (.+)$`)

// ParseNode reads one node file; slug is its file name without .md.
func ParseNode(slug string, b []byte) (*Parsed, error) {
	s := strings.ReplaceAll(string(b), "\r\n", "\n")
	rest, ok := strings.CutPrefix(s, "---\n")
	head, body, ok2 := strings.Cut(rest, "\n---\n")
	if !ok || !ok2 {
		return nil, fmt.Errorf("%w: %s has no frontmatter between --- lines", ErrInvalid, slug)
	}
	var doc yaml.Node
	if err := yaml.Unmarshal([]byte(head), &doc); err != nil || len(doc.Content) == 0 || doc.Content[0].Kind != yaml.MappingNode {
		return nil, fmt.Errorf("%w: %s frontmatter: %v", ErrInvalid, slug, err)
	}
	p := &Parsed{Fields: map[string]any{}}
	var updated *time.Time
	m := doc.Content[0].Content
	for i := 0; i+1 < len(m); i += 2 {
		k, v := m[i].Value, value(m[i+1])
		switch k {
		case "type":
			p.Type, _ = v.(string)
		case "title":
			p.Title, _ = v.(string)
		case "state":
			p.State, _ = v.(string)
		case "updated": // the node's own change time: the date of its lines that carry none
			if raw := m[i+1].Value; len(raw) >= 10 {
				if at, err := time.Parse(time.DateOnly, raw[:10]); err == nil {
					updated = &at
				}
			}
		case "links":
			for _, l := range m[i+1].Content {
				var e struct{ Rel, To string }
				if l.Decode(&e) != nil || e.Rel == "" || e.To == "" {
					return nil, fmt.Errorf("%w: %s links: each item is {rel, to}", ErrInvalid, slug)
				}
				p.Edges = append(p.Edges, client.KnowEdge{Rel: e.Rel, Dst: e.To})
			}
		default:
			p.Fields[k] = v
		}
	}
	if !typeName.MatchString(p.Type) || !slugRe.MatchString(slug) {
		return nil, fmt.Errorf("%w: %s: type %q and file name must be like work and platform-431", ErrInvalid, slug, p.Type)
	}
	p.ID = p.Type + "/" + slug
	for _, e := range cairnEdges { // the arrays that are edges come first, as Cairn writes them
		ids, _ := p.Fields[e.key].([]any)
		delete(p.Fields, e.key)
		var es []client.KnowEdge
		for _, id := range ids {
			to := fmt.Sprint(id)
			if !strings.Contains(to, "/") {
				to = e.to + "/" + to
			}
			es = append(es, client.KnowEdge{Src: p.ID, Rel: e.rel, Dst: to})
		}
		p.Edges = append(es, p.Edges...)
	}
	for i := range p.Edges {
		p.Edges[i].Src = p.ID
	}
	// the body: `# title`, then everything that is not Decisions, Context or Log
	lines := strings.Split(strings.TrimLeft(body, "\n"), "\n")
	if len(lines) > 0 && strings.HasPrefix(lines[0], "# ") {
		lines = lines[1:]
	}
	var keep []string
	section := ""
	for i := 0; i < len(lines); i++ {
		l := lines[i]
		if h, ok := strings.CutPrefix(l, "## "); ok {
			section = map[string]string{"Decisions": "decision", "Context": "context", "Log": "log"}[strings.TrimSpace(h)]
			if section != "" {
				continue
			}
		}
		if section == "" {
			keep = append(keep, l)
			continue
		}
		if !strings.HasPrefix(l, "- ") {
			continue // blank lines between items
		}
		// The lines of a multi-line entry, indented two spaces (Export's indent); a blank line inside
		// it may have lost its two spaces to an editor.
		var more string
		for ; i+1 < len(lines) && (strings.HasPrefix(lines[i+1], "  ") ||
			lines[i+1] == "" && i+2 < len(lines) && strings.HasPrefix(lines[i+2], "  ")); i++ {
			more += "\n" + strings.TrimPrefix(lines[i+1], "  ")
		}
		e := client.KnowEntryIn{Section: section}
		if section == "context" {
			e.Text, e.Ref = l[2:]+more, ""
			if i := strings.LastIndex(e.Text, " → "); i >= 0 {
				e.Text, e.Ref = e.Text[:i], e.Text[i+len(" → "):]
			}
		} else if d := dated.FindStringSubmatch(l); d != nil {
			at, _ := time.Parse(time.DateOnly, d[1])
			e.Text, e.At = d[2]+more, &at
		} else {
			e.Text = l[2:] + more
		}
		sum := sha256.Sum256([]byte(p.ID + "\x00" + l + more))
		e.Key = "import:" + hex.EncodeToString(sum[:12])
		p.Entries = append(p.Entries, e)
	}
	if b := strings.TrimSpace(strings.Join(keep, "\n")); b != "" {
		p.Fields[BodyField] = b
	}
	// A line without a date happened when the node last changed, not when it is imported; a node
	// without lines gets one, so its last activity is that date too.
	if updated != nil {
		for i := range p.Entries {
			if p.Entries[i].At == nil {
				p.Entries[i].At = updated
			}
		}
		if len(p.Entries) == 0 {
			sum := sha256.Sum256([]byte(p.ID + "\x00imported"))
			p.Entries = append(p.Entries, client.KnowEntryIn{Section: "log", At: updated, Key: "import:" + hex.EncodeToString(sum[:12]),
				Text: "imported; last changed " + updated.Format(time.DateOnly)})
		}
	}
	return p, nil
}

// value is a YAML node as a field value: a string, an int, a bool, a list, or a map.
func value(n *yaml.Node) any {
	switch n.Kind {
	case yaml.SequenceNode:
		out := []any{}
		for _, c := range n.Content {
			out = append(out, value(c))
		}
		return out
	case yaml.MappingNode:
		var m map[string]any
		_ = n.Decode(&m)
		return m
	}
	switch n.Tag {
	case "!!int":
		if i, err := strconv.Atoi(n.Value); err == nil {
			return i
		}
	case "!!bool":
		return n.Value == "true"
	case "!!null":
		return nil
	}
	return n.Value // strings, and dates and timestamps as written
}
