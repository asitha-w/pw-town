package know

import (
	"bytes"
	"cmp"
	"encoding/json"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/asitha-w/pw-town/internal/api/client"
)

// Export and import of OKF Markdown in Cairn's bundle form, ported from
// Cairn's examples/bundle and schemas/: one file per node, frontmatter from the fields, the
// title as `# `, then the node's body (kept as written: an intro, Gotchas, Runbooks), then the
// sections Decisions, Context and Log from its entries. The edges Cairn keeps as frontmatter
// arrays map to relations; every other relation is a `links:` list of {rel, to}.

// Folder is where a type's nodes live in a bundle: Cairn's plural folders for its three types.
func Folder(typ string) string {
	return cmp.Or(map[string]string{"system": "systems", "person": "people"}[typ], typ)
}

// fmOrder is the order frontmatter keys are written in (Cairn's); other fields follow, sorted.
var fmOrder = []string{"type", "title", "state", "stage", "resource", "access", "look_in", "handle", "role", "env",
	"aliases", "systems", "people", "blocked_by", "links", "gh_state", "gh_updated", "last_actor", "updated",
	"priority", "priority_by"}

// quoted are the string fields Cairn always writes as JSON strings (crn sets them json.dumps'd).
var quoted = map[string]bool{"state": true, "access": true, "look_in": true}

// ExportNode renders one node: n with its edges out (relation -> ids, in the order made) and all
// its entries, oldest first.
func ExportNode(n client.KnowNode, out map[string][]string, entries []client.KnowEntry) []byte {
	fm := map[string]any{"type": n.Type, "title": n.Title}
	for k, v := range n.Fields {
		if k != BodyField {
			fm[k] = v
		}
	}
	if n.State != "" {
		fm["state"] = n.State
	}
	if n.Type == "work" {
		fm["updated"] = n.UpdatedAt.UTC().Format(time.DateOnly)
	}
	rels := maps.Clone(out)
	for _, e := range cairnEdges {
		if ids, ok := rels[e.rel]; ok || n.Type == "work" {
			ids = slices.Clone(ids)
			if e.key != "blocked_by" {
				for i, id := range ids {
					_, ids[i], _ = strings.Cut(id, "/")
				}
			}
			if ids == nil {
				ids = []string{}
			}
			fm[e.key] = ids
			delete(rels, e.rel)
		}
	}
	var links []map[string]string
	for _, rel := range slices.Sorted(maps.Keys(rels)) {
		for _, id := range rels[rel] {
			links = append(links, map[string]string{"rel": rel, "to": id})
		}
	}
	if len(links) > 0 {
		fm["links"] = links
	}
	var b bytes.Buffer
	b.WriteString("---\n")
	keys := slices.DeleteFunc(slices.Sorted(maps.Keys(fm)), func(k string) bool { return slices.Contains(fmOrder, k) })
	for _, k := range append(slices.DeleteFunc(slices.Clone(fmOrder), func(k string) bool { _, ok := fm[k]; return !ok }), keys...) {
		fmt.Fprintf(&b, "%s: %s\n", k, yamlValue(fm[k], quoted[k]))
	}
	fmt.Fprintf(&b, "---\n# %s\n", n.Title)
	if body, _ := n.Fields[BodyField].(string); body != "" {
		fmt.Fprintf(&b, "\n%s\n", strings.TrimSpace(body))
	}
	for _, s := range []struct{ name, section string }{{"Decisions", "decision"}, {"Context", "context"}, {"Log", "log"}} {
		var lines []string
		for _, e := range entries {
			switch {
			case e.Section != s.section:
			case e.Section == "context":
				lines = append(lines, "- "+indent(e.Text)+" → "+e.Ref)
			default:
				lines = append(lines, "- "+e.At.UTC().Format(time.DateOnly)+" "+indent(e.Text))
			}
		}
		if len(lines) > 0 || n.Type == "work" { // a work node has all three, as Cairn's schema
			fmt.Fprintf(&b, "\n## %s\n", s.name)
		}
		if len(lines) > 0 {
			fmt.Fprintf(&b, "\n%s\n", strings.Join(lines, "\n"))
		}
	}
	return b.Bytes()
}

// indent writes a multi-line entry as one Markdown list item: each line after the first is
// indented two spaces, which Import takes back off.
func indent(text string) string {
	return strings.ReplaceAll(text, "\n", "\n  ")
}

// IndexFile is the bundle's index.md (OKF 0.2).
const IndexFile = "---\nokf_version: \"0.2\"\n---\n"

func yamlValue(v any, quote bool) string {
	switch x := v.(type) {
	case string:
		return scalar(x, quote, false)
	case []string:
		return flow(x)
	case []any:
		s := make([]string, len(x))
		for i, e := range x {
			s[i] = fmt.Sprint(e)
		}
		return flow(s)
	case []map[string]string:
		s := make([]string, len(x))
		for i, m := range x {
			s[i] = fmt.Sprintf("{rel: %s, to: %s}", scalar(m["rel"], false, true), scalar(m["to"], false, true))
		}
		return "[" + strings.Join(s, ", ") + "]"
	}
	b, _ := json.Marshal(v) // numbers, booleans
	return string(b)
}

func flow(items []string) string {
	s := make([]string, len(items))
	for i, x := range items {
		s[i] = scalar(x, false, true)
	}
	return "[" + strings.Join(s, ", ") + "]"
}

var plainUnsafe = regexp.MustCompile(`^[-?:,\[\]{}#&*!|>'"%@` + "`" + `\s]|: | #|\s$|^$|^(true|false|yes|no|null|~|[-+]?[0-9.]+)$`)

// scalar writes s plain when YAML reads it back as the same string, else as a JSON string.
func scalar(s string, quote, inFlow bool) string {
	if quote || plainUnsafe.MatchString(strings.ToLower(s)) || strings.ContainsAny(s, "\n\t") || inFlow && strings.ContainsAny(s, ",[]{}") {
		var b bytes.Buffer
		enc := json.NewEncoder(&b)
		enc.SetEscapeHTML(false) // <year> stays <year>, as Cairn writes it
		_ = enc.Encode(s)
		return strings.TrimSuffix(b.String(), "\n")
	}
	return s
}
