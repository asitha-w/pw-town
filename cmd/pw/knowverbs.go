package main

import (
	"context"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"unicode"

	"github.com/spf13/cobra"

	"github.com/asitha-w/pw-town/internal/api/client"
)

// knowOpts are the flags the know verbs share; each verb registers the ones it takes.
type knowOpts struct {
	title, ref, key, stage, typ, since string
	fields, on                         []string
	folded                             bool
	version, priority, n, limit        int
}

// knowUsage is the help of each shared flag.
var knowUsage = map[string]string{
	"title":    "the node's title (required)",
	"field":    "a field as k=v; repeat for more",
	"ref":      "the path or URL that holds the depth (required)",
	"key":      "idempotency key: a second write with it changes nothing",
	"stage":    "the stage (work: active, parked, blocked, done)",
	"priority": "the priority, 1 (highest) to 9",
	"on":       "a work node it waits on; repeat for more",
	"lines":    "how many of the latest lines; 0 for all",
	"type":     "only nodes of this type",
	"limit":    "at most this many nodes",
	"since":    "only nodes active within this window: 24h, 7d, 30d (newest entry, or last change)",
	"version":  "the version you read (get, describe); refused with exit 1 if the node changed since",
}

func (o *knowOpts) register(cmd *cobra.Command, names []string) {
	strs := map[string]*string{"title": &o.title, "ref": &o.ref, "key": &o.key, "stage": &o.stage, "type": &o.typ, "since": &o.since}
	ints := map[string]*int{"priority": &o.priority, "version": &o.version, "limit": &o.limit}
	for _, name := range names {
		f, u := cmd.Flags(), knowUsage[name]
		switch {
		case name == "field":
			f.StringArrayVar(&o.fields, name, nil, u)
		case name == "folded":
			f.BoolVar(&o.folded, name, false, "also the nodes folded into a digest")
		case name == "on":
			f.StringArrayVar(&o.on, name, nil, u)
		case name == "lines":
			f.IntVarP(&o.n, name, "n", 20, u)
		case ints[name] != nil:
			f.IntVar(ints[name], name, 0, u)
		default:
			f.StringVar(strs[name], name, "", u)
		}
	}
}

// knowVerb is one `pw know` verb. run returns what --json prints and the line(s) printed without it.
type knowVerb struct {
	use, short, long string
	args             cobra.PositionalArgs
	flags            []string
	run              func(context.Context, *client.Client, []string, *knowOpts) (any, string, error)
}

func (v knowVerb) command() *cobra.Command {
	o := &knowOpts{}
	var asJSON bool
	cmd := &cobra.Command{Use: v.use, Short: v.short, Long: v.short + ".\n\n" + v.long, Args: v.args,
		RunE: func(cmd *cobra.Command, args []string) error {
			c, err := coreClient()
			if err != nil {
				return err
			}
			out, text, err := v.run(cmd.Context(), c, args, o)
			if err != nil {
				return err
			}
			if asJSON {
				return json.NewEncoder(cmd.OutOrStdout()).Encode(out)
			}
			fmt.Fprintln(cmd.OutOrStdout(), strings.TrimRight(text, "\n"))
			return nil
		}}
	cmd.Flags().BoolVar(&asJSON, "json", false, "print the core's answer as JSON")
	o.register(cmd, v.flags)
	return cmd
}

// parseFields reads k=v pairs; v is JSON when it parses (3, true, ["a"], null removes the field),
// otherwise a string.
func parseFields(kvs []string) (map[string]any, error) {
	m := map[string]any{}
	for _, kv := range kvs {
		k, v, ok := strings.Cut(kv, "=")
		if !ok || k == "" {
			return nil, exitErr(ExitError, "%q is not k=v", kv)
		}
		var x any
		if json.Unmarshal([]byte(v), &x) != nil {
			x = v
		}
		m[k] = x
	}
	return m, nil
}

func written(n client.KnowNode, err error) (any, string, error) {
	return n, fmt.Sprintf("%s: version %d", n.ID, n.Version), err
}

func entry(section string) func(context.Context, *client.Client, []string, *knowOpts) (any, string, error) {
	return func(ctx context.Context, c *client.Client, a []string, o *knowOpts) (any, string, error) {
		e, err := c.KnowAddEntry(ctx, a[0], client.KnowEntryIn{Section: section, Text: a[1], Ref: o.ref, Key: o.key})
		what := section + " recorded"
		if e.Replayed {
			what = "already recorded under that key; nothing changed"
		}
		return e, e.Node + ": " + what, err
	}
}

// link makes link and unlink: <src> <rel> <dst>.
func link(add bool) func(context.Context, *client.Client, []string, *knowOpts) (any, string, error) {
	return func(ctx context.Context, c *client.Client, a []string, o *knowOpts) (any, string, error) {
		out, err := c.KnowLink(ctx, client.KnowEdge{Src: a[0], Rel: a[1], Dst: a[2]}, add)
		if err != nil {
			return nil, "", err
		}
		return out, edgeLine(out, add), nil
	}
}

func edgeLine(e client.KnowEdge, add bool) string {
	what := "unlinked"
	if add {
		what = "linked"
	}
	if !e.Changed {
		what = "already " + what + "; nothing changed"
	}
	return fmt.Sprintf("%s %s %s: %s", e.Src, e.Rel, e.Dst, what)
}

// block links <id> blocked_by each --on and sets stage blocked (the core refuses a cycle). unblock
// removes the --on links, or all of them when none is given, and leaves the stage alone: the stage
// is the human's.
func block(add bool) func(context.Context, *client.Client, []string, *knowOpts) (any, string, error) {
	return func(ctx context.Context, c *client.Client, a []string, o *knowOpts) (any, string, error) {
		on := o.on
		if add && len(on) == 0 {
			return nil, "", exitErr(ExitError, "--on <work node> is required")
		}
		if !add && len(on) == 0 {
			d, err := c.KnowDescribe(ctx, a[0])
			if err != nil {
				return nil, "", err
			}
			if on = d.Out["blocked_by"]; len(on) == 0 {
				return map[string]any{"edges": []client.KnowEdge{}}, d.Node.ID + ": not blocked on anything", nil
			}
		}
		var edges []client.KnowEdge
		var lines []string
		for _, dst := range on {
			e, err := c.KnowLink(ctx, client.KnowEdge{Src: a[0], Rel: "blocked_by", Dst: dst}, add)
			if err != nil {
				return nil, "", err
			}
			edges, lines = append(edges, e), append(lines, edgeLine(e, add))
		}
		res := map[string]any{"edges": edges}
		if add {
			n, err := c.KnowPatch(ctx, a[0], client.KnowPatch{Fields: map[string]any{"stage": "blocked"}})
			if err != nil {
				return nil, "", err
			}
			res["node"], lines = n, append(lines, n.ID+": stage blocked")
		}
		return res, strings.Join(lines, "\n"), nil
	}
}

// shown puts text someone wrote on one line, its control characters (terminal escapes) escaped.
func shown(s string) string {
	var b strings.Builder
	for _, r := range s {
		if unicode.IsControl(r) {
			b.WriteString(strings.Trim(strconv.QuoteRune(r), "'"))
		} else {
			b.WriteRune(r)
		}
	}
	return b.String()
}

var knowVerbs = []knowVerb{
	{use: "find <words>...", short: "Find nodes by words: full text, fuzzy titles and aliases, and meaning when embed runs",
		long: "Ranks nodes by their title, aliases, state and entries, a misspelt word still finding its title,\n" +
			"fused into one ranking; the best first. --type, --stage and --priority narrow it; --since keeps\n" +
			"only what was active in a window (24h, then 7d, then 30d: look near before you look far).",
		args: cobra.MinimumNArgs(1), flags: []string{"type", "stage", "priority", "limit", "since", "folded"},
		run: func(ctx context.Context, c *client.Client, a []string, o *knowOpts) (any, string, error) {
			hits, err := c.KnowFind(ctx, client.KnowFind{Q: strings.Join(a, " "), Type: o.typ, Stage: o.stage, Priority: o.priority, Limit: o.limit, Since: o.since, Folded: o.folded})
			if len(hits) == 0 {
				return []client.KnowHit{}, "no matches", err
			}
			var b strings.Builder
			for _, h := range hits {
				fmt.Fprintf(&b, "%-7s %-34s %s · %s\n", h.Type, h.ID, shown(h.Title), h.Last.Local().Format("2006-01-02"))
				if h.Type == "work" {
					fmt.Fprintf(&b, "        %s · %s\n", h.Stage, shown(h.State))
				}
			}
			return hits, b.String(), err
		}},
	{use: "get <id>", short: "Print a node and its fields as JSON",
		long: "<id> is <type>/<slug> or a short id: 431 is the one node whose slug is 431 or, for work, ends in -431.",
		args: cobra.ExactArgs(1),
		run: func(ctx context.Context, c *client.Client, a []string, o *knowOpts) (any, string, error) {
			n, err := c.KnowGet(ctx, a[0])
			f, _ := json.MarshalIndent(n.Fields, "", "  ")
			return n, fmt.Sprintf("%s (%s, version %d, by %s)\n%s\nstate: %s\n%s", n.ID, n.Type, n.Version, n.UpdatedBy, shown(n.Title), shown(n.State), f), err
		}},
	{use: "describe <id>", short: "Print one screen (at most 2000 characters) about a node",
		long: "State, stage, priority, fields, links in both directions (-> out, <- in) by relation, the last 5\n" +
			"decisions, the last 10 context lines and the last 10 log lines, each labelled with its writer.",
		args: cobra.ExactArgs(1),
		run: func(ctx context.Context, c *client.Client, a []string, o *knowOpts) (any, string, error) {
			d, err := c.KnowDescribe(ctx, a[0])
			return d, d.Text, err
		}},
	{use: "logs <id>", short: "Print a node's log, oldest first", args: cobra.ExactArgs(1), flags: []string{"lines"},
		long: "The latest -n lines of the node's log (0: all of it), each with its date and writer.",
		run: func(ctx context.Context, c *client.Client, a []string, o *knowOpts) (any, string, error) {
			es, err := c.KnowEntries(ctx, a[0], "log", o.n)
			var b strings.Builder
			for _, e := range es {
				fmt.Fprintf(&b, "- %s [%s] %s\n", e.At.UTC().Format("2006-01-02 15:04"), e.By, shown(e.Text))
			}
			return es, b.String(), err
		}},
	{use: "new <type> <slug>", short: "Create the node <type>/<slug>", args: cobra.ExactArgs(2), flags: []string{"title", "field"},
		long: "The slug matches [a-z0-9][a-z0-9-]*. Fields are checked against the type: a work node needs\n" +
			"--field stage=active (or parked, blocked, done). A value is JSON when it parses (3, true, [\"a\"]),\n" +
			"otherwise a string. An existing id is refused with exit 1.",
		run: func(ctx context.Context, c *client.Client, a []string, o *knowOpts) (any, string, error) {
			f, err := parseFields(o.fields)
			if err != nil {
				return nil, "", err
			}
			return written(c.KnowNew(ctx, client.KnowNew{Type: a[0], Slug: a[1], Title: o.title, Fields: f}))
		}},
	{use: "set <id> k=v...", short: "Set fields of a node", args: cobra.MinimumNArgs(2), flags: []string{"version"},
		long: "A value is JSON when it parses, otherwise a string; k=null removes the field. Each field is\n" +
			"checked against its owner: a field a producer owns (gh_*) is refused with exit 4.",
		run: func(ctx context.Context, c *client.Client, a []string, o *knowOpts) (any, string, error) {
			f, err := parseFields(a[1:])
			if err != nil {
				return nil, "", err
			}
			return written(c.KnowPatch(ctx, a[0], client.KnowPatch{Fields: f, Version: o.version}))
		}},
	{use: "state <id> \"<one sentence>\"", short: "Say where a node stands, in at most 300 characters",
		long: "One sentence: what is true, what it waits on, the open PR. --stage and --priority ride along;\n" +
			"setting the priority makes it yours (priority_by human), so the GitHub sweep leaves it alone.",
		args: cobra.ExactArgs(2), flags: []string{"stage", "priority", "version"},
		run: func(ctx context.Context, c *client.Client, a []string, o *knowOpts) (any, string, error) {
			f := map[string]any{}
			if o.stage != "" {
				f["stage"] = o.stage
			}
			if o.priority != 0 {
				f["priority"] = o.priority
			}
			return written(c.KnowPatch(ctx, a[0], client.KnowPatch{State: &a[1], Fields: f, Version: o.version}))
		}},
	{use: "log <id> \"<text>\"", short: "Append a line to a node's log: what landed", args: cobra.ExactArgs(2), flags: []string{"key"},
		long: "With --key, a replay of the same write changes nothing.", run: entry("log")},
	{use: "decide <id> \"<text>\"", short: "Record a decision on a node, and why", args: cobra.ExactArgs(2), flags: []string{"key"},
		long: "With --key, a replay of the same write changes nothing.", run: entry("decision")},
	{use: "context <id> \"<finding>\" --ref <path|url>", short: "Record a finding whose depth lives in a file or URL",
		long: "One sentence on the node; the detail stays at --ref. With --key, a replay changes nothing.",
		args: cobra.ExactArgs(2), flags: []string{"ref", "key"}, run: entry("context")},
	{use: "link <src> <rel> <dst>", short: "Link two nodes by a relation their type declares", args: cobra.ExactArgs(3),
		long: "The relations are the source type's x-relations (work: concerns, involves, blocked_by; system:\n" +
			"part_of, runs_on, depends_on; person: owns). A link already there changes nothing.", run: link(true)},
	{use: "unlink <src> <rel> <dst>", short: "Remove a link", args: cobra.ExactArgs(3),
		long: "A link that is not there changes nothing.", run: link(false)},
	{use: "fold <digest> <id>...", short: "Fold work nodes into a digest: find then shows the digest, not them",
		long: "The digest is a work node that says what the folded nodes say together. Each folded node gets\n" +
			"folded_into and a folds link from the digest; nothing is deleted, pw know describe still reads\n" +
			"them, and pw know set <id> folded_into=null brings one back.", args: cobra.MinimumNArgs(2),
		run: func(ctx context.Context, c *client.Client, a []string, _ *knowOpts) (any, string, error) {
			for _, id := range a[1:] {
				if _, err := c.KnowLink(ctx, client.KnowEdge{Src: a[0], Rel: "folds", Dst: id}, true); err != nil {
					return nil, "", fmt.Errorf("%s: %w", id, err)
				}
				if _, err := c.KnowPatch(ctx, id, client.KnowPatch{Fields: map[string]any{"folded_into": a[0]}}); err != nil {
					return nil, "", fmt.Errorf("%s: %w", id, err)
				}
			}
			return map[string]any{"digest": a[0], "folded": a[1:]}, fmt.Sprintf("%s folds %d node(s)", a[0], len(a)-1), nil
		}},
	{use: "block <id> --on <id>...", short: "Mark work as waiting on other work: link blocked_by and set stage blocked",
		long: "Work nodes only. Repeat --on for each blocker. A blocker that already waits on <id>, directly or\n" +
			"through others, is refused: it would close a cycle.", args: cobra.ExactArgs(1), flags: []string{"on"}, run: block(true)},
	{use: "unblock <id> [--on <id>...]", short: "Remove blocked_by links: the named ones, or all of them",
		long: "The stage stays as it is: the stage is the human's; when the last blocker lands, ask, then set it\n" +
			"with pw know state <id> \"<sentence>\" --stage active.", args: cobra.ExactArgs(1), flags: []string{"on"}, run: block(false)},
	{use: "check", short: "Read in the knowledge files you edited or pulled, and list those that do not validate",
		long: "The files in <town>/knowledge are the town's knowledge; edit them in any editor or pull with git.\n" +
			"The core reads changes in every minute; check does it now. A file that does not validate is\n" +
			"left as it is and listed with why; its node keeps its last good form until you fix it.\n" +
			"Exit 1 when one does not validate.", args: cobra.NoArgs, run: index("check")},
	{use: "rebuild", short: "Rebuild the town's search index of knowledge from the files alone",
		long: "The index in the database is derived from the files: rebuild deletes it and reads every file\n" +
			"again in one transaction. Reviews of playbooks are not in the files and are kept.", args: cobra.NoArgs, run: index("rebuild")},
}

// index runs pw know check or rebuild: the counts, and each file that does not validate.
func index(verb string) func(context.Context, *client.Client, []string, *knowOpts) (any, string, error) {
	return func(ctx context.Context, c *client.Client, _ []string, _ *knowOpts) (any, string, error) {
		var out client.KnowIndex
		if _, err := c.Do(ctx, "POST", "/v1/know/"+verb, nil, &out); err != nil {
			return nil, "", err
		}
		var b strings.Builder
		fmt.Fprintf(&b, "%s: read %d file(s); the index holds %v node(s) by type, %d entries, %d links", verb, out.Read, out.Nodes, out.Entries, out.Edges)
		for _, p := range out.Problems {
			fmt.Fprintf(&b, "\n  knowledge/%s: %s", p.Path, p.Why)
		}
		if len(out.Problems) > 0 {
			return out, b.String(), exitErr(ExitError, "%s\n%d file(s) do not validate", b.String(), len(out.Problems))
		}
		return out, b.String(), nil
	}
}
