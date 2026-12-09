package main

import (
	"cmp"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"
	"unicode"

	"github.com/spf13/cobra"

	"github.com/asitha-w/pw-town/internal/api/client"
	"github.com/asitha-w/pw-town/internal/runes"
)

func newNow() *cobra.Command {
	var asJSON bool
	cmd := &cobra.Command{
		Use:   "now [--json]",
		Short: "What the town's page shows, in the terminal: what needs you, problems, what is running now, open Threads",
		Long: "Reads GET /v1/townhall, the snapshot the town's page is built from: Needs you,\n" +
			"Problems and notes in their order, each with the command that settles it, then the agents and the\n" +
			"watches running now and the open Threads. --json prints the snapshot.",
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			var th client.TownHall
			if err := do(cmd, http.MethodGet, "/v1/townhall", nil, &th); err != nil {
				return err
			}
			if asJSON {
				enc := json.NewEncoder(cmd.OutOrStdout())
				enc.SetIndent("", "  ")
				return enc.Encode(th)
			}
			printNow(cmd.OutOrStdout(), th)
			return nil
		},
	}
	cmd.Flags().BoolVar(&asJSON, "json", false, "print the snapshot as JSON")
	return cmd
}

// clean keeps text from agents and clusters on one line and free of terminal control sequences.
func clean(s string, n int) string {
	s = strings.Map(func(r rune) rune {
		if unicode.IsControl(r) {
			return ' '
		}
		return r
	}, s)
	return runes.Cut(s, n, "…")
}

func ago(t time.Time) string { return time.Since(t).Round(time.Second).String() }

// tag is what goes before a row's long id: the short id and the name, "A12 · ingress-find-302s · ",
// each only when the row has it.
func tag(short string, name ...string) string {
	s := ""
	for _, x := range append([]string{short}, name...) {
		if x != "" {
			s += x + " · "
		}
	}
	return s
}

func printNow(w io.Writer, th client.TownHall) {
	t := th.Town
	fmt.Fprintf(w, "%s · %s · runners %d/%d · %d need you · %d threads live · $%.2f of $%.2f today\n",
		t.Name, t.Health, t.Seen, t.Runners, t.NeedYou, t.Threads, t.TodayUSD, t.LimitUSD)
	groups := []struct{ name, sev string }{{"Needs you", "blocked"}, {"Problems", "broken degraded"}, {"Notes", "note"}}
	for _, g := range groups {
		var rows []client.Attention
		for _, a := range th.Attention {
			if strings.Contains(g.sev, a.Severity) {
				rows = append(rows, a)
			}
		}
		if len(rows) == 0 {
			continue
		}
		fmt.Fprintf(w, "\n%s (%d)\n", g.name, len(rows))
		for _, a := range rows {
			age := ""
			if !a.Since.IsZero() {
				age = ago(a.Since)
			}
			fmt.Fprintf(w, "  %-8s %5s  %s%s  [%s]\n", strings.ToUpper(a.Severity), age, tag(a.Short), clean(cmp.Or(a.About, a.Title), 110), a.ID)
			if s := asks(a.Ask, a.Link, "", "           "); s != "" {
				fmt.Fprintln(w, s[1:]) // without its leading newline
			}
			if a.Command != "" {
				who := "through your session"
				if a.ByOverseer {
					who = "on your word"
				}
				fmt.Fprintf(w, "           %s: %s\n", who, a.Command)
			}
		}
	}
	ag := th.Agents
	fmt.Fprintf(w, "\nRunning now\n  Agents (%d running · %d waiting · %d queued)\n", ag.Running, ag.Waiting, ag.Queued)
	for _, r := range ag.Rows {
		switch {
		case r.Task == "":
			fmt.Fprintf(w, "    %s%s · %s · thread %s · %s\n", tag(r.Short), r.Investigation, r.State, r.Thread, ago(r.Started))
		case r.State == "parked":
			fmt.Fprintf(w, "    %s%s · %s · parked %s · waiting on %s\n", tag(r.Short, r.Name), r.Task, r.Kind, ago(r.Started), cmp.Or(r.WaitingOn, "the Mayor"))
		default:
			quiet := ""
			if r.Quiet {
				quiet = " · QUIET"
			}
			fmt.Fprintf(w, "    %s%s · %s · %s · %s · %d turns · $%.2f · runner %s%s\n", tag(r.Short, r.Name), r.Task, r.Kind, r.Profile, ago(r.Started),
				r.Turns, r.CostUSD, cmp.Or(r.Runner, "-"), quiet)
			if r.Last != "" {
				fmt.Fprintf(w, "      last: %s\n", clean(r.Last, 80))
			}
		}
	}
	lane := th.Watches
	fmt.Fprintf(w, "  Watches (%d running now)\n", lane.Running)
	for _, r := range lane.Rows {
		fmt.Fprintf(w, "    %swatch %s %s · %s %s\n", tag(r.Short), r.Name, r.Run, r.State, ago(r.Started))
	}
	for _, n := range lane.Next {
		state := n.State
		if n.Kind != "watch" { // a job or upkeep: its cron, no next while paused
			next := "none while paused"
			if !n.At.IsZero() {
				next = n.At.Local().Format("01-02 15:04")
			}
			fmt.Fprintf(w, "    %s %s: %s, %s, next %s\n", n.Kind, n.Name, state, n.Cron, next)
			continue
		}
		switch n.State {
		case "paused":
			fmt.Fprintf(w, "    %swatch %s: PAUSED (every %dm)\n", tag(n.Short), n.Name, n.EveryMin)
			continue
		case "waiting":
			state = "waiting on connection " + n.WaitingOn
		}
		fmt.Fprintf(w, "    %swatch %s: %s, every %dm, next about %s\n", tag(n.Short), n.Name, state, n.EveryMin, n.At.Local().Format("15:04"))
	}
	for _, q := range lane.Queues {
		fmt.Fprintf(w, "    queue %s: %d waiting · %d running · oldest %ds\n", q.Name, q.Waiting, q.Running, q.OldestS)
	}
	fmt.Fprintf(w, "\nThreads (%d), by theme\n", len(th.Threads))
	printThemes(w, th.Threads)
}

// printThemes prints threads under one header line per theme: its count and how many need you.
func printThemes(w io.Writer, rows []client.ThreadRow) {
	for _, g := range client.Themes(rows) {
		need := ""
		if g.NeedsYou > 0 {
			need = fmt.Sprintf(" · %d need you", g.NeedsYou)
		}
		fmt.Fprintf(w, "  %s (%d%s)\n", cmp.Or(g.Theme, "not filed yet"), len(g.Threads), need)
		for _, tp := range g.Threads {
			inv := ""
			if tp.Investigation != "" {
				inv = " · " + tp.Investigation
			}
			if tp.NeedsYou {
				inv += " · NEEDS YOU"
			}
			fmt.Fprintf(w, "    %-10s %s · %s%s\n", tp.ID, clean(tp.Title, 80), threadMarks(tp.State, tp.Seen, tp.Work), inv)
		}
	}
}
