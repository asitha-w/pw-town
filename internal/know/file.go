package know

// One node is one Markdown file, <type>/<slug>.md: YAML frontmatter for the typed fields, the body
// under the title, then the sections the town reads (docs/design/knowledge.md). ParseNode reads
// what Render writes, and what a person writes by hand or a bundle brings.

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"maps"
	"path"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"gopkg.in/yaml.v3"

	"github.com/asitha-w/pw-town/internal/api/client"
)

// fmEdges are the frontmatter arrays a bundle may give links in: the relation and the type it points at.
var fmEdges = []struct{ key, rel, to string }{
	{"systems", "concerns", "system"}, {"people", "involves", "person"}, {"blocked_by", "blocked_by", "work"}}

// BodyField is the field that keeps a node's Markdown body: what is not a section the town reads.
const BodyField = "body"

// A File is one node as its file says it: what Render writes and ParseNode reads.
type File struct {
	ID, Type, Title, State string
	Fields                 map[string]any
	Edges                  []client.KnowEdge // in the file's order; By "" is human
	Entries                []Entry           // in the file's order
	Reviewed               string            // a playbook's review, shown only: "<version> <time>"
}

// Entry is one decision, context or log line. At nil: the line gave no date. By "" is human.
type Entry struct {
	client.KnowEntryIn
	By string
}

// sections are the headings the town reads, in the order Render writes them.
var sections = []struct{ head, name string }{{"Links", "links"}, {"Decisions", "decision"}, {"Context", "context"}, {"Log", "log"}}

const stamp = "2006-01-02 15:04:05Z"

var (
	dated   = regexp.MustCompile(`^(\d{4}-\d{2}-\d{2})(?: (\d{2}:\d{2}:\d{2})Z)? (.+)$`)
	written = regexp.MustCompile(`^\[(human|producer:[a-z*][a-z0-9-]*)\] (.*)$`)
	keyed   = regexp.MustCompile(` <!-- k: (.+) -->$`)
	linkRe  = regexp.MustCompile(`^- ([a-z][a-z_]*) \[[^\]]*\]\(([^)\s]+)\)(?: \[(human|producer:[a-z*][a-z0-9-]*)\])?\s*$`)
)

// ParseNode reads one node file; slug is its file name without .md.
func ParseNode(slug string, b []byte) (*File, error) {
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
	p := &File{Fields: map[string]any{}}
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
		case "reviewed": // shown from knowledge.reviews; a file never says it
		case "updated": // a bundle's change time: the date of its lines that carry none
			if raw := m[i+1].Value; len(raw) >= 10 {
				if at, err := time.Parse(time.DateOnly, raw[:10]); err == nil {
					updated = &at
				}
			}
		case "links":
			for _, l := range m[i+1].Content {
				var e struct{ Rel, To, By string }
				if l.Decode(&e) != nil || e.Rel == "" || e.To == "" {
					return nil, fmt.Errorf("%w: %s links: each item is {rel, to}", ErrInvalid, slug)
				}
				p.Edges = append(p.Edges, client.KnowEdge{Rel: e.Rel, Dst: e.To, By: e.By})
			}
		default:
			p.Fields[k] = v
		}
	}
	if !typeName.MatchString(p.Type) || !slugRe.MatchString(slug) {
		return nil, fmt.Errorf("%w: %s: type %q and file name must be like work and platform-431", ErrInvalid, slug, p.Type)
	}
	p.ID = p.Type + "/" + slug
	for _, e := range fmEdges { // the arrays that are edges come first
		ids, _ := p.Fields[e.key].([]any)
		delete(p.Fields, e.key)
		var es []client.KnowEdge
		for _, id := range ids {
			to := fmt.Sprint(id)
			if !strings.Contains(to, "/") {
				to = e.to + "/" + to
			}
			es = append(es, client.KnowEdge{Rel: e.rel, Dst: to})
		}
		p.Edges = append(es, p.Edges...)
	}
	// the body: `# title`, then everything that is not a section the town reads
	lines := strings.Split(strings.TrimLeft(body, "\n"), "\n")
	if len(lines) > 0 && strings.HasPrefix(lines[0], "# ") {
		lines = lines[1:]
	}
	var keep []string
	section := ""
	for i := 0; i < len(lines); i++ {
		l := lines[i]
		if h, ok := strings.CutPrefix(l, "## "); ok {
			section = ""
			for _, s := range sections {
				if strings.TrimSpace(h) == s.head {
					section = s.name
				}
			}
			if section != "" {
				continue
			}
		}
		switch {
		case section == "":
			keep = append(keep, l)
			continue
		case !strings.HasPrefix(l, "- "):
			continue // blank lines between items
		case section == "links":
			lm := linkRe.FindStringSubmatch(l)
			if lm == nil {
				return nil, fmt.Errorf("%w: %s: a line under Links is `- <rel> [<title>](../<type>/<slug>.md)`, not %q", ErrInvalid, slug, l)
			}
			dir, file := path.Split(strings.TrimSuffix(lm[2], ".md"))
			p.Edges = append(p.Edges, client.KnowEdge{Rel: lm[1], Dst: path.Base(dir) + "/" + file, By: lm[3]})
			continue
		}
		// The lines of a multi-line entry, indented two spaces; a blank line inside
		// it may have lost its two spaces to an editor.
		var more string
		for ; i+1 < len(lines) && (strings.HasPrefix(lines[i+1], "  ") ||
			lines[i+1] == "" && i+2 < len(lines) && strings.HasPrefix(lines[i+2], "  ")); i++ {
			more += "\n" + strings.TrimPrefix(lines[i+1], "  ")
		}
		p.Entries = append(p.Entries, parseEntry(section, l[2:], more))
	}
	if b := strings.TrimSpace(strings.Join(keep, "\n")); b != "" {
		p.Fields[BodyField] = b
	}
	for i := range p.Edges {
		p.Edges[i].Src = p.ID
		if p.Edges[i].By == Human {
			p.Edges[i].By = ""
		}
	}
	// A bundle's line without a date happened when the node last changed; a node without lines
	// gets one, so its last activity is that date too.
	if updated != nil {
		for i := range p.Entries {
			if p.Entries[i].At == nil {
				p.Entries[i].At = updated
			}
		}
		if len(p.Entries) == 0 {
			sum := sha256.Sum256([]byte(p.ID + "\x00imported"))
			p.Entries = append(p.Entries, Entry{KnowEntryIn: client.KnowEntryIn{Section: "log", At: updated,
				Key: "import:" + hex.EncodeToString(sum[:12]), Text: "imported; last changed " + updated.Format(time.DateOnly)}})
		}
	}
	return p, nil
}

// parseEntry reads `<date>[ <time>Z] [<writer>] <text>[ → <ref>][ <!-- k: <key> -->]` and the lines after it.
func parseEntry(section, first, more string) Entry {
	e := Entry{KnowEntryIn: client.KnowEntryIn{Section: section}}
	if k := keyed.FindStringSubmatch(first); k != nil {
		e.Key, first = k[1], strings.TrimSuffix(first, k[0])
	}
	if d := dated.FindStringSubmatch(first); d != nil {
		at, err := time.Parse(time.DateOnly+" 15:04:05", d[1]+" "+map[bool]string{true: d[2], false: "00:00:00"}[d[2] != ""])
		if err == nil {
			e.At, first = &at, d[3]
		}
	}
	if w := written.FindStringSubmatch(first); w != nil {
		e.By, first = w[1], w[2]
	}
	if e.By == Human {
		e.By = ""
	}
	e.Text = first + more
	if section == "context" {
		if i := strings.LastIndex(e.Text, " → "); i >= 0 {
			e.Text, e.Ref = e.Text[:i], e.Text[i+len(" → "):]
		}
	}
	return e
}

// Render writes a node's file. titles names the nodes its links point at (a link's text); a
// missing one is the slug.
func Render(f *File, titles map[string]string) []byte {
	var head yaml.Node
	head.Kind = yaml.MappingNode
	add := func(k string, v any) {
		var vn yaml.Node
		_ = vn.Encode(v) // values from JSON
		head.Content = append(head.Content, &yaml.Node{Kind: yaml.ScalarNode, Value: k}, &vn)
	}
	add("type", f.Type)
	add("title", f.Title)
	if f.State != "" {
		add("state", f.State)
	}
	for _, k := range slices.Sorted(maps.Keys(f.Fields)) {
		if k != BodyField {
			add(k, f.Fields[k])
		}
	}
	if f.Reviewed != "" {
		add("reviewed", f.Reviewed)
	}
	var b bytes.Buffer
	b.WriteString("---\n")
	enc := yaml.NewEncoder(&b)
	enc.SetIndent(2)
	_ = enc.Encode(&head)
	fmt.Fprintf(&b, "---\n# %s\n", oneLine(f.Title))
	if body, _ := f.Fields[BodyField].(string); body != "" {
		fmt.Fprintf(&b, "\n%s\n", body)
	}
	for _, s := range sections {
		var out []string
		if s.name == "links" {
			for _, e := range f.Edges {
				_, slug, _ := strings.Cut(e.Dst, "/")
				text := strings.NewReplacer("[", "(", "]", ")").Replace(oneLine(cmpOr(titles[e.Dst], slug)))
				l := fmt.Sprintf("- %s [%s](../%s.md)", e.Rel, text, e.Dst)
				if e.By != "" && e.By != Human {
					l += " [" + e.By + "]"
				}
				out = append(out, l)
			}
		}
		for _, e := range f.Entries {
			if e.Section == s.name {
				out = append(out, renderEntry(e))
			}
		}
		if len(out) > 0 {
			fmt.Fprintf(&b, "\n## %s\n\n%s\n", s.head, strings.Join(out, "\n"))
		}
	}
	return b.Bytes()
}

func renderEntry(e Entry) string {
	var l strings.Builder
	l.WriteString("- ")
	if e.At != nil {
		l.WriteString(e.At.UTC().Format(stamp) + " ")
	}
	text := e.Text
	if e.Ref != "" {
		text += " → " + e.Ref
	}
	first, more, _ := strings.Cut(text, "\n")
	if e.By != "" && e.By != Human || written.MatchString(first) || e.At == nil && dated.MatchString(first) {
		l.WriteString("[" + cmpOr(e.By, Human) + "] ")
	}
	l.WriteString(first)
	if e.Key != "" {
		l.WriteString(" <!-- k: " + e.Key + " -->")
	}
	if more != "" {
		l.WriteString("\n  " + strings.ReplaceAll(more, "\n", "\n  "))
	}
	return l.String()
}

func oneLine(s string) string { return strings.ReplaceAll(s, "\n", " ") }

func cmpOr(a, b string) string {
	if a != "" {
		return a
	}
	return b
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
	case "!!float":
		if f, err := strconv.ParseFloat(n.Value, 64); err == nil {
			return f
		}
	case "!!bool":
		return n.Value == "true"
	case "!!null":
		return nil
	}
	return n.Value // strings, and dates and timestamps as written
}
