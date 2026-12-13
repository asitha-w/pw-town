package main

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/asitha-w/pw-town/internal/api/client"
)

func newNow() *cobra.Command {
	var asJSON, oneLine bool
	cmd := &cobra.Command{
		Use:   "now [--line] [--json]",
		Short: "What needs you, what is wrong, what is running, the live Works and what they wait on, the settled findings, and the link to the town's page",
		Long: "--line prints the town in one line: what needs you, the trouble if any, the Works live, today's spend and\n" +
			"the stop; a town whose core does not answer is down.",
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			out := cmd.OutOrStdout()
			if oneLine {
				ctx, cancel := context.WithTimeout(cmd.Context(), 10*time.Second)
				defer cancel()
				fmt.Fprintln(out, fetchLine(ctx))
				return nil
			}
			var h client.Hall
			if err := do(cmd, http.MethodGet, "/v1/townhall", nil, &h); err != nil {
				return err
			}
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
			fmt.Fprintf(out, "\nTrouble (%d)\n", len(trouble(h)))
			for _, p := range trouble(h) {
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
				if w.Follow != nil {
					fmt.Fprintln(out, "    "+w.Follow.Words(time.Now()))
				}
			}
			fmt.Fprintf(out, "\nSettled (%d): answered, printed again unchanged, no Work (pw again <work> to look again)\n", len(h.Settled))
			for _, st := range h.Settled {
				fmt.Fprintf(out, "  %s · %s · %s · settled %s, seen %s\n    %s\n", st.Key, st.Watch, st.Work, client.Ago(time.Since(st.At)),
					client.Ago(time.Since(st.SeenAt)), line(st.Answer))
			}
			if c, err := coreClient(); err == nil {
				fmt.Fprintf(out, "\nThe town's page: %s/\n", strings.TrimSuffix(c.URL, "/"))
			}
			return nil
		},
	}
	cmd.Flags().BoolVar(&asJSON, "json", false, "print the Town Hall snapshot as JSON")
	cmd.Flags().BoolVar(&oneLine, "line", false, "the town in one line")
	return cmd
}

// trouble is the problems that are not notes.
func trouble(h client.Hall) []client.Problem {
	return slices.DeleteFunc(slices.Clone(h.Problems), func(p client.Problem) bool { return p.Severity == "note" })
}

// fetchLine is "<name> · <n> need you[ · <k> trouble] · <m> Works live · <today's spend>" from the
// Town Hall, in pw now's words, or "<name> · town down".
func fetchLine(ctx context.Context) string {
	name := "the town"
	if _, c, err := loadTown(); err == nil {
		name = c.Name
	}
	var h client.Hall
	cl, err := coreClient()
	if err == nil {
		_, err = cl.Do(ctx, http.MethodGet, "/v1/townhall", nil, &h)
	}
	if err != nil {
		return name + " · town down"
	}
	stopped, bad := map[bool]string{true: " · STOPPED"}[h.Town.Stop != nil], ""
	if n := len(trouble(h)); n > 0 {
		bad = fmt.Sprintf(" · %d trouble", n)
	}
	return fmt.Sprintf("%s · %d need you%s · %d Works live · %s%s", cmp.Or(h.Town.Name, name), h.Town.NeedYou, bad, h.Town.Works, h.Town.Spend(), stopped)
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
