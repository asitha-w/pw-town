package main

// pw show: one command for anything with an id.

import (
	"bytes"
	"cmp"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/asitha-w/pw-town/internal/api/client"
	"github.com/asitha-w/pw-town/internal/town"
)

func newShow() *cobra.Command {
	var asJSON, given, transcript bool
	cmd := &cobra.Command{
		Use:   "show <id|name> [--given] [--transcript] [--json]",
		Short: "Anything with an id: a Work's state and story, a run, a watch, job or role, an item, a connection, a record",
		Long: "work-7        the Work's state (goal, plan, answer so far, news, what you said, waits, runs) and its story in\n" +
			"              order, live or finished; --given adds what each of its runs was given\n" +
			"run-12        what an agent run was given (the exact prompt, masked), what it found, its steps, cost and\n" +
			"              tool calls; --transcript prints its transcript (claude's stream-json) instead\n" +
			"watch-3 job-1 the definition, its versions, state, schedule and last runs, and the item a proposal waits on\n" +
			"role-2        the role as its file (save it, edit it, pw define it)\n" +
			"item-4        the question, its options, the replies it takes and its Work\n" +
			"connection-3  the agreement, the never list, what a change through it counts as and the commands run under it\n" +
			"playbook/<slug> the level it has earned (look, propose, finish) and the evidence\n" +
			"record-812    the record\n\n" +
			"A watch's, job's or role's name works too where only one of them has it. DBOS keeps a finished Work's\n" +
			"runs for limits.history_days; after that its record and knowledge node stay.",
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			x, err := resolve(cmd, args[0])
			if err != nil {
				return err
			}
			var v any
			var print func(io.Writer)
			switch x.Kind {
			case "work":
				var p client.WorkPage
				v, print = &p, func(w io.Writer) { showWork(w, p, given) }
				err = do(cmd, http.MethodGet, "/v1/work/"+url.PathEscape(x.Ref), nil, &p)
			case "run":
				if transcript {
					c, err := coreClient()
					if err != nil {
						return err
					}
					b, err := c.Raw(cmd.Context(), "/v1/runs/"+url.PathEscape(x.Ref)+"/transcript?file=stream")
					if err == nil {
						_, err = cmd.OutOrStdout().Write(b)
					}
					return err
				}
				var p client.RunPage
				v, print = &p, func(w io.Writer) { showRun(w, p.Work, p.Run) }
				err = do(cmd, http.MethodGet, "/v1/runs/"+url.PathEscape(x.ID), nil, &p)
			case "watch", "job":
				v, print, err = showDef(cmd, x)
			case "role":
				var r town.Role
				r, err = pick(cmd, "/v1/roles", func(r town.Role) bool { return r.Name == x.Ref }, x.ID+" is retired")
				v, print = r, func(w io.Writer) { showRole(w, r) }
			case "item":
				v, print, err = showItem(cmd, x)
			case "connection":
				var c client.Connection
				c, err = pick(cmd, "/v1/connections", func(c client.Connection) bool { return c.ID == x.ID }, "no connection "+x.ID)
				v, print = c, func(w io.Writer) { showConnection(w, c) }
			case "playbook":
				var l client.Level
				l, err = pick(cmd, "/v1/levels", func(l client.Level) bool { return l.Playbook == x.Ref }, "no playbook "+x.Ref)
				v, print = l, func(w io.Writer) { showLevel(w, l) }
			case "record":
				var r client.Record
				v, print = &r, func(w io.Writer) { showRecord(w, r) }
				err = do(cmd, http.MethodGet, "/v1/records/"+url.PathEscape(x.ID), nil, &r)
			default:
				err = exitErr(ExitError, "%s is a %s: pw show does not know that kind", x.ID, x.Kind)
			}
			if err != nil {
				return err
			}
			if asJSON {
				return json.NewEncoder(cmd.OutOrStdout()).Encode(v)
			}
			print(cmd.OutOrStdout())
			return nil
		},
	}
	cmd.Flags().BoolVar(&asJSON, "json", false, "print JSON")
	cmd.Flags().BoolVar(&given, "given", false, "a Work: also what each of its runs was given")
	cmd.Flags().BoolVar(&transcript, "transcript", false, "a run: print its transcript")
	return cmd
}

// showWork is a Work's state, then its story in order.
func showWork(out io.Writer, p client.WorkPage, given bool) {
	w := p.Work
	fmt.Fprintf(out, "%s · %s · %s%s · key %s · $%.2f\n", w.ID, w.Ref, w.Source, map[bool]string{true: " " + w.Watch}[w.Watch != ""], w.Key, w.SpentUSD)
	if p.Live {
		fmt.Fprintf(out, "live · %s · round %d\n", w.Phase, w.Round)
	} else if r := p.Record; r != nil {
		fmt.Fprintf(out, "finished %s · %s %s%s · %d rounds · %s\n", day(r.At), r.Outcome, r.Reason, map[bool]string{true: " · closed " + r.Closed}[r.Closed != ""], r.Rounds, r.Record)
	}
	para(out, "title", w.Title)
	para(out, "goal", w.Goal)
	for _, st := range w.Plan {
		fmt.Fprintf(out, "plan %s %s %s: %s\n", st.ID, st.Do, st.Role+st.Name, line(st.Text))
	}
	para(out, "answer so far, by "+w.By, w.Answer)
	if n := w.News; n != nil {
		fmt.Fprintf(out, "news: seen %d more · %s · %s\n", n.Seen, n.State, line(n.Summary))
	}
	if f := w.Follow; f != nil {
		fmt.Fprintf(out, "following: %s%s\n", f.Words(time.Now()), map[bool]string{true: " · " + f.URL}[f.URL != ""])
	}
	if w.CameBack != "" {
		fmt.Fprintf(out, "came back: its finding returned after %s ended verified (a miss for that Work's playbook)\n", w.CameBack)
	}
	for _, s := range w.Said {
		fmt.Fprintf(out, "you said %s: %s\n", day(s.At), line(s.Text))
	}
	for _, it := range w.Waits {
		fmt.Fprintf(out, "waits on you: %s %s\n  %s\n", it.Item, line(it.Question), strings.Join(it.Replies, "\n  "))
	}
	for _, r := range p.Runs {
		fmt.Fprintf(out, "run %s · %s · %s %s · $%.2f · %d steps · %d calls\n", r.ID, who(r), r.Status, r.Outcome, r.CostUSD, len(r.Steps), len(r.Calls))
		if r.Found != "" {
			fmt.Fprintln(out, "  found: "+line(r.Found))
		}
		if given && r.Given != nil {
			printGiven(out, *r.Given, "  ")
		}
	}
	fmt.Fprintln(out, "\nStory")
	for _, s := range p.Story {
		usd := ""
		if s.USD > 0 {
			usd = fmt.Sprintf(" · $%.2f", s.USD)
		}
		fmt.Fprintf(out, "%s  %-8s %s%s%s\n", day(s.At), s.What, map[bool]string{true: s.Ref + " "}[s.Ref != ""], line(s.Text), usd)
	}
	if p.Pruned {
		fmt.Fprintln(out, "(DBOS no longer keeps its workflow: what it asked and its runs are gone; its record and knowledge stay)")
	}
	if p.Node != "" {
		fmt.Fprintln(out, "knowledge: pw know describe "+p.Node)
	}
}

func printGiven(out io.Writer, g client.Given, indent string) {
	role := "none"
	if g.Role != "" {
		role = fmt.Sprintf("%s v%d", g.Role, g.RoleVersion)
	}
	fmt.Fprintf(out, "%sgiven: %s on %s · profile %s · role %s · playbook %s · connections %s · %d turns, $%.2f\n%s%s\n", indent, g.Kind, g.Model, g.Profile, role,
		cmp.Or(g.Playbook, "none"), cmp.Or(strings.Join(g.Uses, ", "), "none"), g.MaxTurns, g.MaxUSD, indent, strings.ReplaceAll(g.Prompt, "\n", "\n"+indent))
}

// showRun is one agent run: what it was given, what it found, its steps, cost and tool calls.
func showRun(out io.Writer, work string, r client.RunRow) {
	fmt.Fprintf(out, "%s · a run of %s · %s · %s %s · $%.2f · started %s\n", r.ID, work, who(r), r.Status, r.Outcome, r.CostUSD, day(r.Started))
	if r.Found != "" {
		para(out, "found", r.Found)
	}
	for _, s := range r.Steps {
		fmt.Fprintf(out, "step %d %s · %dms%s\n", s.ID, s.Name, s.Ms, map[bool]string{true: " · " + s.Error}[s.Error != ""])
	}
	for _, c := range r.Calls {
		fmt.Fprintf(out, "call %s · %s · exit %d%s · %s\n", c.ID, c.Connection, c.Exit, map[bool]string{true: " · refused: " + c.Rule}[c.State == "refused"], line(c.Command))
	}
	if r.Given != nil {
		fmt.Fprintln(out)
		printGiven(out, *r.Given, "")
	}
}

// showDef is a watch or a job: its schedule as the page shows it, its versions (the live and the
// proposed with their text), the item a proposal waits on, and a watch's last runs.
func showDef(cmd *cobra.Command, x thing) (any, func(io.Writer), error) {
	var d struct {
		Versions []defRow `json:"versions"`
	}
	var h client.Hall
	var runs []client.WatchRun
	if err := do(cmd, http.MethodGet, "/v1/defs/"+x.Kind+"/"+url.PathEscape(x.Ref), nil, &d); err != nil {
		return nil, nil, err
	}
	if err := do(cmd, http.MethodGet, "/v1/townhall", nil, &h); err != nil {
		return nil, nil, err
	}
	if x.Kind == town.WatchKind {
		if err := do(cmd, http.MethodGet, "/v1/defs/watch/"+url.PathEscape(x.Ref)+"/runs", nil, &runs); err != nil {
			return nil, nil, err
		}
	}
	return map[string]any{"versions": d.Versions, "runs": runs}, func(out io.Writer) {
		fmt.Fprintf(out, "%s · %s %s\n", x.ID, x.Kind, x.Ref)
		for _, s := range h.Schedules {
			if s.ID == x.ID {
				fmt.Fprintf(out, "%s · every %s · last %s · next %s · %d live Works\n", s.State, s.Every, when(s.Last), when(&s.Next), s.LiveWorks)
				if s.Paused != nil {
					fmt.Fprintf(out, "paused %s %s\n", day(s.Paused.At), s.Paused.Note)
				}
				if s.DelayS > 0 {
					fmt.Fprintf(out, "in backoff after %d failures: the next tick waits %s\n", s.Failures, time.Duration(s.DelayS)*time.Second)
				}
				if s.LastError != "" {
					fmt.Fprintln(out, "last error: "+line(s.LastError))
				}
			}
		}
		for _, v := range d.Versions {
			fmt.Fprintf(out, "v%-3d %-9s %s\n", v.Version, v.State, day(v.At))
		}
		for _, v := range d.Versions {
			if v.State == "active" || v.State == "paused" || v.State == "proposed" {
				fmt.Fprintf(out, "\n-- v%d (%s) --\n%s\n", v.Version, v.State, strings.TrimRight(v.Body, "\n"))
				if v.State == "proposed" && x.Kind == town.WatchKind {
					fmt.Fprintln(out, "-- trial: "+trialLine(v.Trial))
				}
				for _, it := range h.Inbox {
					if it.Work == fmt.Sprintf("proposal:%s/%s@%d", x.Kind, x.Ref, v.Version) {
						fmt.Fprintf(out, "approval waits: pw reply %s approve (or reject)\n", it.Item)
					}
				}
			}
		}
		if x.Kind == town.WatchKind {
			fmt.Fprintln(out, "\nRuns")
			if len(runs) == 0 {
				fmt.Fprintln(out, "none recorded")
			}
			for _, r := range runs {
				fmt.Fprintf(out, "%s %s · %s v%d · %s · %d findings, %d new Works, %d gone\n", day(r.At), r.ID, r.Kind, r.Version, r.Outcome, r.Findings, r.Opened, r.Resolved)
				if r.Error != "" {
					fmt.Fprintln(out, "  error: "+line(r.Error))
				}
			}
		}
	}, nil
}

// showRole is a role as its file.
func showRole(out io.Writer, r town.Role) {
	fmt.Fprintf(out, "# pw-role: %s\n# about: %s\n", r.Name, r.About)
	for i, v := range []string{strings.Join(r.Connections, ", "), r.Model, map[bool]string{true: "true"}[r.Quiet]} {
		if v != "" {
			fmt.Fprintf(out, "# %s: %s\n", []string{"connections", "model", "quiet"}[i], v)
		}
	}
	fmt.Fprintln(out, r.Body)
}

// showItem is an open item from the inbox; an item no longer open names its Work.
func showItem(cmd *cobra.Command, x thing) (any, func(io.Writer), error) {
	var h client.Hall
	if err := do(cmd, http.MethodGet, "/v1/townhall", nil, &h); err != nil {
		return nil, nil, err
	}
	i := slices.IndexFunc(h.Inbox, func(it client.Item) bool { return it.Item == x.ID })
	if i < 0 {
		var p client.WorkPage
		do(cmd, http.MethodGet, "/v1/work/"+url.PathEscape(x.Ref), nil, &p)
		return nil, nil, exitErr(ExitError, "%s is no longer open%s", x.ID, map[bool]string{true: ": its Work is pw show " + p.Work.ID}[p.Work.ID != ""])
	}
	it := h.Inbox[i]
	return it, func(out io.Writer) {
		fmt.Fprintf(out, "%s · %s · %s ago\n", it.Item, cmp.Or(it.WorkID, it.Work), ago(it.Since))
		para(out, "Work", it.Title)
		para(out, "question", it.Question)
		fmt.Fprintf(out, "options: %s\n", cmp.Or(strings.Join(it.Options, " | "), "any text"))
		for _, r := range it.Replies {
			fmt.Fprintln(out, "  "+r)
		}
	}, nil
}

func showConnection(out io.Writer, c client.Connection) {
	health := "not checked yet (pw doctor)"
	if c.Health != nil {
		health = healthWord(*c.Health) + " · " + c.Health.Detail
	}
	fmt.Fprintf(out, "%s · %s · %s · %s · %s\nhealth: %s\nagreed %s: %s\nnever: %s\nchanges: %s%s\nreads beside the tool's own: %s\nnamespaces: %s\ncommands: %d in 7 days, %d refused, the last %s\n",
		c.ID, c.State, c.Name, c.Tool, cmp.Or(c.Label, c.Target), health, day(c.AgreedAt), c.Agreement, cmp.Or(strings.Join(c.Never, "; "), "none"),
		c.Changes, map[string]string{"none": " (read only: every change is refused)", "propose": " (a change needs a Work at propose or finish, or your leave)",
			"finish": " (a change needs a Work at finish, or your leave)"}[c.Changes], cmp.Or(strings.Join(c.Reads, "; "), "none"),
		cmp.Or(strings.Join(c.Namespaces, ", "), "any (no hold)"), c.Calls7d, c.Refused7d, when(c.LastCall))
	if c.RevokedAt != nil {
		fmt.Fprintf(out, "revoked %s\n", day(*c.RevokedAt))
	}
}

// showLevel is a playbook's level and the evidence for it.
func showLevel(out io.Writer, l client.Level) {
	fmt.Fprintf(out, "%s · %s\nlevel: %s · version %s\nwhy: %s\nreviewed: %s · good runs since the last miss: %d of %d for finish · misses: %d, the last %s\n",
		l.Playbook, l.Title, l.Level, l.Version, l.Why, map[bool]string{true: "yes, " + when(l.ReviewedAt), false: "no"}[l.Reviewed], l.Good, l.Need,
		l.Misses, when(l.LastMiss))
}

func showRecord(out io.Writer, r client.Record) {
	fmt.Fprintf(out, "%s · %s %s · %s\n", r.ID, r.Kind, r.Name, r.At.Local().Format("2006-01-02 15:04:05"))
	if r.Work != "" || r.Run != "" {
		fmt.Fprintf(out, "work %s · run %s\n", cmp.Or(r.Work, "-"), cmp.Or(r.Run, "-"))
	}
	for i, v := range []json.RawMessage{r.Labels, r.Measures, r.Body} {
		var b bytes.Buffer
		if len(v) > 0 && string(v) != "{}" && string(v) != "null" && json.Indent(&b, v, "  ", "  ") == nil {
			fmt.Fprintf(out, "%s:\n  %s\n", []string{"labels", "measures", "body"}[i], b.String())
		}
	}
}

func when(t *time.Time) string {
	if t == nil || t.IsZero() {
		return "never"
	}
	return day(*t)
}

func para(out io.Writer, name, text string) {
	if text = strings.TrimSpace(text); text != "" {
		fmt.Fprintf(out, "%s:\n  %s\n", name, strings.ReplaceAll(text, "\n", "\n  "))
	}
}

// pick is the one of a list (GET path) that ok takes; none is the error missing.
func pick[T any](cmd *cobra.Command, path string, ok func(T) bool, missing string) (T, error) {
	var xs []T
	var none T
	if err := do(cmd, http.MethodGet, path, nil, &xs); err != nil {
		return none, err
	}
	if i := slices.IndexFunc(xs, ok); i >= 0 {
		return xs[i], nil
	}
	return none, exitErr(ExitError, "%s", missing)
}
