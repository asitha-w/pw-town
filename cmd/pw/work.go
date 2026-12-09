package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"os"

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
	worker, _ := assets.FS.ReadFile("skills/worker/SKILL.md")
	mayor, _ := assets.FS.ReadFile("skills/mayor/SKILL.md")
	(&runner.Steps{Env: env, Claude: []string{"claude"}, Pw: pw, Settings: settings,
		Skills: map[string]string{"worker": string(worker), "mayor": string(mayor)}}).Register(ctx)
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
	w.AddCommand(logCmd, &cobra.Command{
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
