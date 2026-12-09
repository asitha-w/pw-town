package main

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/asitha-w/pw-town/internal/api/client"
)

func newView() *cobra.Command {
	return &cobra.Command{
		Use: "view", Short: "Print the link to the town's page (read-only, on this machine)", Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			c, err := coreClient()
			if err != nil {
				return err
			}
			fmt.Fprintln(cmd.OutOrStdout(), strings.TrimSuffix(c.URL, "/")+"/")
			return nil
		},
	}
}

func newNow() *cobra.Command {
	var asJSON bool
	cmd := &cobra.Command{
		Use: "now [--json]", Short: "What needs you, what is wrong, what is running, and the live Works", Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			var h client.Hall
			if err := do(cmd, http.MethodGet, "/v1/townhall", nil, &h); err != nil {
				return err
			}
			out := cmd.OutOrStdout()
			if asJSON {
				return json.NewEncoder(out).Encode(h)
			}
			t := h.Town
			fmt.Fprintf(out, "%s · %s · %d/%d runners · %s\n", t.Name, t.Health, t.Seen, t.Runners, t.Spend())
			if t.Stop != nil {
				fmt.Fprintf(out, "STOPPED since %s by %s: no run starts, watches do not tick (pw start)\n", day(t.Stop.Since), t.Stop.By)
			}
			fmt.Fprintf(out, "\nNeeds you (%d)\n", len(h.Inbox))
			for _, it := range h.Inbox {
				fmt.Fprintf(out, "  %s · %s · %s ago\n    %s\n", it.Item, it.WorkID, ago(it.Since), line(it.Question))
				for _, r := range it.Replies {
					fmt.Fprintln(out, "    "+r)
				}
			}
			var trouble []client.Problem
			for _, p := range h.Problems {
				if p.Severity != "note" {
					trouble = append(trouble, p)
				}
			}
			fmt.Fprintf(out, "\nTrouble (%d)\n", len(trouble))
			for _, p := range trouble {
				fmt.Fprintf(out, "  %s %s %s: %s\n", p.Severity, p.ID, p.Subject, p.Title)
				if p.Fix != "" {
					fmt.Fprintln(out, "    "+p.Fix)
				}
			}
			fmt.Fprintln(out, "\nRunning")
			n := 0
			for _, w := range h.Works {
				for _, r := range w.Runs {
					n++
					fmt.Fprintf(out, "  %s %s · %s %s · %d turns · $%.2f · %s ago%s\n", r.ID, w.ID, who(r), r.Status, r.Turns, r.CostUSD, ago(r.Started),
						map[bool]string{true: "\n    last: " + r.Last}[r.Last != ""])
				}
			}
			if n == 0 {
				fmt.Fprintln(out, "  no run is going")
			}
			fmt.Fprintf(out, "\nLive Works (%d)\n", len(h.Works))
			for _, w := range h.Works {
				fmt.Fprintf(out, "  %s · %s · round %d · $%.2f · %d waits · %s\n    %s\n", w.ID, w.Phase, w.Round, w.SpentUSD, len(w.Waits), w.Theme, line(w.Title))
			}
			return nil
		},
	}
	cmd.Flags().BoolVar(&asJSON, "json", false, "print the Town Hall snapshot as JSON")
	return cmd
}

func who(r client.RunRow) string {
	if r.Kind == "mayor" {
		return "the Mayor"
	}
	return "step " + r.Step + " (" + r.Profile + ")"
}

func day(t time.Time) string { return t.Local().Format("2006-01-02 15:04") }

// line is text on one line, at most 160 characters.
func line(s string) string {
	s = strings.Join(strings.Fields(s), " ")
	if r := []rune(s); len(r) > 160 {
		return string(r[:159]) + "…"
	}
	return s
}

// workPage reads one Work, live or finished, for pw work log and show.
func workPage(cmd *cobra.Command, id string) (client.WorkPage, error) {
	var p client.WorkPage
	return p, do(cmd, http.MethodGet, "/v1/work/"+url.PathEscape(id), nil, &p)
}

func newWorkLog() *cobra.Command {
	return &cobra.Command{
		Use:   "log <work>",
		Short: "A Work's story in order: its start, rounds, runs, what it asked, your replies and words, how it ended",
		Long: "Live or finished: from the Work's row while it lives, DBOS while it keeps the Work's workflow (its\n" +
			"steps: what it asked and the replies), and town.record (its units and how it ended). A Work whose\n" +
			"workflow DBOS no longer keeps is found by its record or its knowledge node.",
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			p, err := workPage(cmd, args[0])
			if err != nil {
				return err
			}
			out := cmd.OutOrStdout()
			fmt.Fprintf(out, "%s · %s · %s\n", p.Work.ID, map[bool]string{true: "live, " + p.Work.Phase, false: "finished"}[p.Live], line(p.Work.Title))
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
			return nil
		},
	}
}

func newWorkShow() *cobra.Command {
	var asJSON bool
	cmd := &cobra.Command{
		Use: "show <work> [--json]", Short: "A Work's state: goal, plan, answer so far, news, what you said, its waits and runs", Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			p, err := workPage(cmd, args[0])
			if err != nil {
				return err
			}
			out := cmd.OutOrStdout()
			if asJSON {
				return json.NewEncoder(out).Encode(p)
			}
			w := p.Work
			fmt.Fprintf(out, "%s · %s · %s%s · key %s · $%.2f\n", w.ID, w.Ref, w.Source, map[bool]string{true: " " + w.Watch}[w.Watch != ""], w.Key, w.SpentUSD)
			if p.Live {
				fmt.Fprintf(out, "live · %s · round %d\n", w.Phase, w.Round)
			} else if r := p.Record; r != nil {
				fmt.Fprintf(out, "finished %s · %s %s · %d rounds · %s\n", day(r.At), r.Outcome, r.Reason, r.Rounds, r.Record)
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
			}
			if p.Node != "" {
				fmt.Fprintln(out, "knowledge: "+p.Node)
			}
			return nil
		},
	}
	cmd.Flags().BoolVar(&asJSON, "json", false, "print JSON")
	return cmd
}

func para(out io.Writer, name, text string) {
	if text = strings.TrimSpace(text); text != "" {
		fmt.Fprintf(out, "%s:\n  %s\n", name, strings.ReplaceAll(text, "\n", "\n  "))
	}
}
