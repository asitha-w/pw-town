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
	w := &cobra.Command{Use: "work", Short: "The record of an investigation's work, and stopping it"}
	var asJSON bool
	var transcript string
	logCmd := &cobra.Command{
		Use:   "log <inv> [--json] [--transcript <task id>]",
		Short: "An investigation in time order: its plans, steps with findings, tool calls, inbox items and who replied, costs",
		Long: "Text written by agents (findings, questions) is shown as data, labelled with who wrote it.\n" +
			"--transcript <task id> prints one step's transcript (claude's stream-json) instead.",
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			c, err := coreClient()
			if err != nil {
				return err
			}
			ctx, out := cmd.Context(), cmd.OutOrStdout()
			if transcript != "" {
				body, err := c.Raw(ctx, "/v1/tasks/"+url.PathEscape(transcript)+"/transcript?file=stream")
				if err != nil {
					return err
				}
				_, err = out.Write(body)
				return err
			}
			var l client.WorkLog
			if _, err := c.Do(ctx, http.MethodGet, "/v1/investigations/"+url.PathEscape(args[0]), nil, &l); err != nil {
				return err
			}
			if asJSON {
				return json.NewEncoder(out).Encode(l)
			}
			state := "running"
			if l.Outcome != nil {
				state = *l.Outcome
			}
			fmt.Fprintf(out, "%s on %s: %s\n%s · %d rounds · $%.2f\n", l.ID, l.Thread, l.Goal, state, l.Rounds, l.CostUSD)
			for _, e := range l.Entries {
				cost := ""
				if e.USD > 0 {
					cost = fmt.Sprintf(" $%.2f", e.USD)
				}
				fmt.Fprintf(out, "%s  %-5s %s [%s] %s%s\n", e.At.Local().Format("01-02 15:04:05"), e.Kind, e.Ref, e.By, e.Text, cost)
			}
			return nil
		},
	}
	logCmd.Flags().BoolVar(&asJSON, "json", false, "print JSON")
	logCmd.Flags().StringVar(&transcript, "transcript", "", "print this step's transcript")
	given := &cobra.Command{
		Use:   "given <task> [--json]",
		Short: "What one agent run was given: kind, model, profile, role, playbook, connections and the exact prompt, from DBOS's record",
		Long: "A task is an agent's run (run-12, or its task id from pw work log). The prompt is read from the run's recorded\n" +
			"input, as sent; DBOS keeps it for limits.history_days. The skill text each kind is given is on the page's Roles tab.",
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			var g client.Given
			if err := do(cmd, http.MethodGet, "/v1/tasks/"+url.PathEscape(args[0])+"/given", nil, &g); err != nil {
				return err
			}
			out := cmd.OutOrStdout()
			if asJSON {
				return json.NewEncoder(out).Encode(g)
			}
			role := "none"
			if g.Role != "" {
				role = fmt.Sprintf("%s v%d", g.Role, g.RoleVersion)
			}
			fmt.Fprintf(out, "%s · %s on %s · profile %s · role %s · playbook %s · connections %s · %d turns, $%.2f\n\n%s\n",
				g.Task, g.Kind, g.Model, g.Profile, role, cmp.Or(g.Playbook, "none"), cmp.Or(strings.Join(g.Uses, ", "), "none"), g.MaxTurns, g.MaxUSD, g.Prompt)
			return nil
		},
	}
	given.Flags().BoolVar(&asJSON, "json", false, "print JSON")
	w.AddCommand(logCmd, given, &cobra.Command{
		Use:   "stop <inv>",
		Short: "Stop an investigation now, also one waiting for a plan or your ok: it ends stopped, its steps are killed, its Thread is free; or cancel the later look an ended one waits on",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			var out struct{ Stopped string }
			if err := do(cmd, http.MethodPost, client.StopControl(args[0]).Path, nil, &out); err != nil {
				return err
			}
			if out.Stopped == "intake" {
				fmt.Fprintf(cmd.OutOrStdout(), "the later look of %s is cancelled\n", args[0])
				return nil
			}
			fmt.Fprintf(cmd.OutOrStdout(), "stopped: %s\n", args[0])
			return nil
		},
	})
	return w
}
