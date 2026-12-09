package main

import (
	"cmp"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"strings"

	"github.com/spf13/cobra"

	"github.com/dbos-inc/dbos-transact-golang/dbos"

	"github.com/asitha-w/pw-town/assets"
	"github.com/asitha-w/pw-town/internal/api/client"
	"github.com/asitha-w/pw-town/internal/runner"
)

// runnerWork registers the town-app workflows a runner serves beyond watches: plan
// steps and Mayor turns on a runner serving agents queues.
func runnerWork(ctx dbos.Context, env *runner.Env) {
	if !runner.ServesAgents(env.Runner) {
		return
	}
	pw, _ := os.Executable()
	settings, _ := assets.FS.ReadFile("agent-settings.json")
	skills := map[string]string{} // a kind's skill is skills/<kind>/SKILL.md; the theme filer has none (the Roles tab reads the same)
	for _, k := range []string{"worker", "mayor", "theme"} {
		if b, err := assets.FS.ReadFile("skills/" + k + "/SKILL.md"); err == nil {
			skills[k] = string(b)
		}
	}
	(&runner.Steps{Env: env, Claude: []string{"claude"}, Pw: pw, Settings: settings, Skills: skills}).Register(ctx)
}

func newWork() *cobra.Command {
	w := &cobra.Command{Use: "work", Short: "The running Works, what one agent run was given; say to, send back or stop a Work"}
	var asJSON bool
	list := &cobra.Command{
		Use: "list [--json]", Short: "The running Works, newest first: phase, runs going and open waits", Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			var ws []client.Work
			if err := do(cmd, http.MethodGet, "/v1/work", nil, &ws); err != nil {
				return err
			}
			out := cmd.OutOrStdout()
			if asJSON {
				return json.NewEncoder(out).Encode(ws)
			}
			if len(ws) == 0 {
				fmt.Fprintln(out, "no Work runs")
			}
			for _, x := range ws {
				var st struct{ Phase string }
				var runs map[string]json.RawMessage
				json.Unmarshal(x.State, &st)
				json.Unmarshal(x.Progress, &runs)
				fmt.Fprintf(out, "%s · %s · %s · %d runs · %d waits · %s ago\n  %s\n", x.ID, x.Source, st.Phase, len(runs), len(x.Waits), ago(x.StartedAt), x.Title)
			}
			return nil
		},
	}
	list.Flags().BoolVar(&asJSON, "json", false, "print JSON")
	var transcript bool
	given := &cobra.Command{
		Use:   "given <run> [--json] [--transcript]",
		Short: "What one agent run was given: kind, model, profile, role, playbook, connections and the exact prompt, from DBOS's record",
		Long: "A run is run-12 or its workflow id. The prompt is read from the run's recorded input, as sent; DBOS keeps it for\n" +
			"limits.history_days. --transcript prints its transcript (claude's stream-json) instead.",
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			out := cmd.OutOrStdout()
			if transcript {
				c, err := coreClient()
				if err != nil {
					return err
				}
				body, err := c.Raw(cmd.Context(), "/v1/runs/"+url.PathEscape(args[0])+"/transcript?file=stream")
				if err == nil {
					_, err = out.Write(body)
				}
				return err
			}
			var g client.Given
			if err := do(cmd, http.MethodGet, "/v1/runs/"+url.PathEscape(args[0])+"/given", nil, &g); err != nil {
				return err
			}
			if asJSON {
				return json.NewEncoder(out).Encode(g)
			}
			role := "none"
			if g.Role != "" {
				role = fmt.Sprintf("%s v%d", g.Role, g.RoleVersion)
			}
			fmt.Fprintf(out, "%s · %s on %s · profile %s · role %s · playbook %s · connections %s · %d turns, $%.2f\n\n%s\n",
				g.Run, g.Kind, g.Model, g.Profile, role, cmp.Or(g.Playbook, "none"), cmp.Or(strings.Join(g.Uses, ", "), "none"), g.MaxTurns, g.MaxUSD, g.Prompt)
			return nil
		},
	}
	given.Flags().BoolVar(&asJSON, "json", false, "print JSON")
	given.Flags().BoolVar(&transcript, "transcript", false, "print the run's transcript")
	w.AddCommand(list, given, &cobra.Command{
		Use:   "stop <work>",
		Short: "Stop a Work now: its runs are killed, its waits leave the inbox, and it ends stopped (no knowledge is written)",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			return post(cmd, "/v1/work/"+url.PathEscape(args[0])+"/stop", nil, "stopped: "+args[0])
		},
	}, &cobra.Command{
		Use:   "say <work> <words>",
		Short: "Say something to a live Work: it reads it before its next round and while it waits, and its Mayor is told",
		Args:  cobra.ExactArgs(2),
		RunE: func(cmd *cobra.Command, args []string) error {
			return post(cmd, "/v1/work/"+url.PathEscape(args[0])+"/say", map[string]string{"text": args[1]}, "said to "+args[0])
		},
	}, &cobra.Command{
		Use:   "again <work> <what was wrong>",
		Short: "Send a Work back: a finished one starts again on its key, reading what it learned and your words first",
		Long: "A finished Work's key gets a new Work whose Mayor reads the finished one's knowledge node and your words\n" +
			"first. A live Work whose answer waits on you (reply done) works another round with your words instead. A\n" +
			"Work that is still working is refused: tell it with pw work say. A mistake in the town's work is never fixed\n" +
			"by hand: say what was wrong, and the town works again.",
		Args: cobra.ExactArgs(2),
		RunE: func(cmd *cobra.Command, args []string) error {
			var out map[string]string
			if err := do(cmd, http.MethodPost, "/v1/work/"+url.PathEscape(args[0])+"/again", map[string]string{"text": args[1]}, &out); err != nil {
				return err
			}
			fmt.Fprintln(cmd.OutOrStdout(), "working again: "+out["work"])
			return nil
		},
	})
	return w
}
