package main

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strings"

	"github.com/spf13/cobra"

	"github.com/asitha-w/pw-town/internal/api/client"
	"github.com/asitha-w/pw-town/internal/know"
)

// importReport is what pw know import did.
type importReport struct {
	Created, Updated, Stubs, Entries, Edges int
	Skipped                                 map[string][]string `json:",omitempty"` // field -> nodes: not the importer's
}

func newKnowImport() *cobra.Command {
	var asJSON bool
	cmd := &cobra.Command{
		Use:   "import <bundle dir>",
		Short: "Read a Markdown bundle into the town's knowledge; importing again changes nothing",
		Long: "A Markdown bundle is a folder of node files, <folder>/<slug>.md: front matter for fields, links\n" +
			"between files, then the body (index.md, log.md and dot folders are not nodes). The node is\n" +
			"<type>/<slug> from its type: line; systems:, people:, blocked_by: and links: become edges, a\n" +
			"target that does not exist yet becomes a stub node titled by its slug; Decisions, Context and Log\n" +
			"become entries keyed by their content, so a second import is a no-op. The import writes as you\n" +
			"(human): a field the type gives to a producer (gh_* belongs to the GitHub sweep) or does not\n" +
			"declare is skipped and listed. A file of a type the town does not have is refused before anything is written.",
		Example: "  pw know import ~/work/my-bundle",
		Args:    cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			nodes, err := readBundle(args[0])
			if err != nil {
				return err
			}
			c, err := coreClient()
			if err != nil {
				return err
			}
			rep, err := importBundle(cmd, c, nodes)
			if err != nil {
				return err
			}
			if asJSON {
				return json.NewEncoder(cmd.OutOrStdout()).Encode(rep)
			}
			fmt.Fprintf(cmd.OutOrStdout(), "import: %d node(s) created, %d updated, %d stub(s), %d entr(ies), %d edge(s) added\n",
				rep.Created, rep.Updated, rep.Stubs, rep.Entries, rep.Edges)
			for _, f := range slices.Sorted(maps.Keys(rep.Skipped)) {
				fmt.Fprintf(cmd.OutOrStdout(), "  skipped %s on %d node(s): not yours to write\n", f, len(rep.Skipped[f]))
			}
			return nil
		},
	}
	cmd.Flags().BoolVar(&asJSON, "json", false, "print the counts and the skipped fields as JSON")
	return cmd
}

func readBundle(dir string) ([]*know.File, error) {
	var nodes []*know.File
	err := filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		switch {
		case err != nil:
			return err
		case d.IsDir() && p != dir && strings.HasPrefix(d.Name(), "."):
			return filepath.SkipDir
		case d.IsDir() || filepath.Ext(p) != ".md" || filepath.Dir(p) == filepath.Clean(dir) || d.Name() == "index.md" || d.Name() == "log.md":
			return nil
		}
		b, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		// a dot in a file name or a link becomes a dash (repo.name-12 is work/repo-name-12, as the
		// GitHub sweep names it)
		n, err := know.ParseNode(strings.ReplaceAll(strings.TrimSuffix(d.Name(), ".md"), ".", "-"), b)
		if err != nil {
			return fmt.Errorf("%s: %w", p, err)
		}
		for i := range n.Edges {
			n.Edges[i].Dst = strings.ReplaceAll(n.Edges[i].Dst, ".", "-")
		}
		nodes = append(nodes, n)
		return nil
	})
	if err != nil {
		return nil, err
	}
	if len(nodes) == 0 {
		return nil, exitErr(ExitError, "%s has no node files (<folder>/<slug>.md)", dir)
	}
	return nodes, nil
}

func importBundle(cmd *cobra.Command, c *client.Client, nodes []*know.File) (*importReport, error) {
	ctx := cmd.Context()
	types := map[string]*know.Type{}
	for _, n := range nodes {
		if types[n.Type] != nil {
			continue
		}
		t, err := know.Builtin(n.Type)
		if err != nil {
			return nil, exitErr(ExitError, "%s: %v; nothing was written", n.ID, err)
		}
		types[n.Type] = t
	}
	rep := &importReport{Skipped: map[string][]string{}}
	for _, n := range nodes {
		fields := map[string]any{}
		for k, v := range n.Fields {
			if err := know.Check(types[n.Type], know.Human, []string{k}); err != nil {
				rep.Skipped[k] = append(rep.Skipped[k], n.ID)
			} else {
				fields[k] = v
			}
		}
		cur, err := c.KnowGet(ctx, n.ID)
		if notFound(err) {
			_, slug, _ := strings.Cut(n.ID, "/")
			if _, err := c.KnowNew(ctx, client.KnowNew{Type: n.Type, Slug: slug, Title: n.Title, State: n.State, Fields: fields}); err != nil {
				return nil, fmt.Errorf("%s: %w", n.ID, err)
			}
			rep.Created++
			continue
		}
		if err != nil {
			return nil, err
		}
		p := client.KnowPatch{Fields: map[string]any{}, Version: cur.Version}
		for k, v := range fields {
			if !reflect.DeepEqual(norm(cur.Fields[k]), norm(v)) {
				p.Fields[k] = v
			}
		}
		if cur.Title != n.Title {
			p.Title = &n.Title
		}
		if cur.State != n.State {
			p.State = &n.State
		}
		if len(p.Fields) > 0 || p.Title != nil || p.State != nil {
			if _, err := c.KnowPatch(ctx, n.ID, p); err != nil {
				return nil, fmt.Errorf("%s: %w", n.ID, err)
			}
			rep.Updated++
		}
	}
	for _, n := range nodes {
		for _, e := range n.Edges {
			out, err := c.KnowLink(ctx, e, true)
			if notFound(err) { // a target the bundle does not have: a stub of the type the id names
				typ, slug, _ := strings.Cut(e.Dst, "/")
				stub := client.KnowNew{Type: typ, Slug: slug, Title: slug}
				if typ == "work" {
					stub.Fields = map[string]any{"stage": "active"}
				}
				if _, err := c.KnowNew(ctx, stub); err != nil {
					return nil, fmt.Errorf("stub %s for %s %s: %w", e.Dst, n.ID, e.Rel, err)
				}
				rep.Stubs++
				out, err = c.KnowLink(ctx, e, true)
			}
			if err != nil {
				return nil, fmt.Errorf("%s %s %s: %w", e.Src, e.Rel, e.Dst, err)
			}
			if out.Changed {
				rep.Edges++
			}
		}
		for _, l := range n.Entries {
			e := l.KnowEntryIn
			if e.Key == "" { // keyed by its content, so importing again adds nothing
				sum := sha256.Sum256([]byte(n.ID + "\x00" + e.Section + "\x00" + e.Text + "\x00" + e.Ref))
				e.Key = "import:" + hex.EncodeToString(sum[:12])
			}
			// a Context line needs a ref (the core's rule): one without " → <ref>" takes its first
			// URL, and without a URL it is kept as a log line
			if e.Section == "context" && e.Ref == "" {
				if e.Ref = urlRe.FindString(e.Text); e.Ref == "" {
					e.Section = "log"
				}
			}
			got, err := c.KnowAddEntry(ctx, n.ID, e)
			if err != nil {
				return nil, fmt.Errorf("%s %s entry: %w", n.ID, e.Section, err)
			}
			if !got.Replayed {
				rep.Entries++
			}
		}
	}
	return rep, nil
}

var urlRe = regexp.MustCompile(`https?://[^\s)>\]]+`)

func notFound(err error) bool {
	var ce *client.Error
	return errors.As(err, &ce) && ce.Status == http.StatusNotFound
}

// norm makes a value read back as JSON comparable with one parsed from YAML (numbers, lists).
func norm(v any) any {
	b, _ := json.Marshal(v)
	var out any
	_ = json.Unmarshal(b, &out)
	return out
}
