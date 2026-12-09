package main

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/asitha-w/pw-town/internal/api/client"
	"github.com/asitha-w/pw-town/internal/flow"
)

type defRow struct {
	Kind       string          `json:"kind"`
	Name       string          `json:"name"`
	Version    int             `json:"version"`
	Body       string          `json:"body"`
	State      string          `json:"state"`
	Trial      json.RawMessage `json:"trial"`
	ProposedAt time.Time       `json:"proposed_at"`
}

type trialRow struct {
	Run      string `json:"run"`
	OK       bool   `json:"ok"`
	Findings int    `json:"findings"`
	Output   string `json:"output"`
	Error    string `json:"error"`
}

type watchInfo struct {
	Versions []defRow `json:"versions"`
	State    *struct {
		Version     int        `json:"version"`
		LastRunAt   *time.Time `json:"last_run_at"`
		LastOK      *bool      `json:"last_ok"`
		LastError   *string    `json:"last_error"`
		LastOutput  *string    `json:"last_output"`
		Failures    int        `json:"failures"`
		DelayS      int        `json:"delay_s"`
		LiveThreads int        `json:"live_threads"`
	} `json:"state"`
	Runs []client.WatchRun `json:"runs"`
}

func newWatch() *cobra.Command {
	w := &cobra.Command{Use: "watch", Short: "Watches: propose, try, approve, fire, pause, resume, look"}
	get := func(cmd *cobra.Command, name string) (watchInfo, error) {
		var wi watchInfo
		c, err := coreClient()
		if err != nil {
			return wi, err
		}
		if _, err := c.Do(cmd.Context(), http.MethodGet, "/v1/defs/watch/"+name, nil, &wi); err != nil {
			return wi, err
		}
		return wi, nil
	}
	w.AddCommand(&cobra.Command{
		Use: "propose <file>", Short: "Propose a watch (a new version if the name exists) and try it once", Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			body, err := os.ReadFile(args[0])
			if err != nil {
				return err
			}
			var d defRow
			if err := do(cmd, http.MethodPost, "/v1/defs", map[string]string{"kind": "watch", "body": string(body)}, &d); err != nil {
				return err
			}
			fmt.Fprintf(cmd.OutOrStdout(), "proposed %s v%d; trying it once...\n", d.Name, d.Version)
			return trial(cmd, d.Name)
		},
	}, &cobra.Command{
		Use: "trial <name>", Short: "Try the proposed version once and print what it found", Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error { return trial(cmd, args[0]) },
	}, &cobra.Command{
		Use: "list", Short: "The watches: live or newest version of each", Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			var ds []defRow
			if err := do(cmd, http.MethodGet, "/v1/defs", nil, &ds); err != nil {
				return err
			}
			for _, d := range ds {
				if d.Kind == "watch" {
					fmt.Fprintf(cmd.OutOrStdout(), "%-24s v%-3d %s\n", d.Name, d.Version, d.State)
				}
			}
			return nil
		},
	}, &cobra.Command{
		Use: "show <name>", Short: "A watch: its versions, the live script, the last run and the backoff", Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			wi, err := get(cmd, args[0])
			if err != nil {
				return err
			}
			out := cmd.OutOrStdout()
			for _, d := range wi.Versions {
				fmt.Fprintf(out, "v%-3d %-9s proposed %s\n", d.Version, d.State, d.ProposedAt.Local().Format("2006-01-02 15:04"))
			}
			if st := wi.State; st != nil {
				ok := "-"
				if st.LastOK != nil {
					ok = map[bool]string{true: "ok", false: "failed"}[*st.LastOK]
				}
				fmt.Fprintf(out, "\nlast run: %s (v%d) %s; %d failed in a row; %d live Threads\n", when(st.LastRunAt), st.Version, ok, st.Failures, st.LiveThreads)
				if st.DelayS > 0 {
					fmt.Fprintf(out, "in backoff: the next tick waits %s\n", time.Duration(st.DelayS)*time.Second)
				}
				if st.LastError != nil {
					fmt.Fprintf(out, "error: %s\n", *st.LastError)
				}
				if st.LastOutput != nil && *st.LastOutput != "" {
					fmt.Fprintf(out, "output:\n%s\n", strings.TrimRight(*st.LastOutput, "\n"))
				}
			}
			for _, d := range wi.Versions {
				if d.State == "active" || d.State == "paused" || d.State == "proposed" {
					var tr trialRow
					_ = json.Unmarshal(d.Trial, &tr)
					fmt.Fprintf(out, "\n-- v%d (%s) --\n%s", d.Version, d.State, d.Body)
					if d.State == "proposed" {
						fmt.Fprintln(out, "-- trial --")
						printTrial(out, d.Trial, tr)
					}
				}
			}
			return nil
		},
	}, &cobra.Command{
		Use: "runs <name> [run id]", Short: "A watch's last runs, newest first; with a run id, what that run printed", Args: cobra.RangeArgs(1, 2),
		RunE: func(cmd *cobra.Command, args []string) error {
			wi, err := get(cmd, args[0])
			if err != nil {
				return err
			}
			out := cmd.OutOrStdout()
			for _, r := range wi.Runs {
				if len(args) == 2 {
					if r.ID == args[1] {
						fmt.Fprint(out, r.Output)
						if r.Error != "" {
							fmt.Fprintf(out, "error: %s\n", r.Error)
						}
						return nil
					}
					continue
				}
				state := "ok"
				if !r.OK {
					state = "FAILED"
				}
				fmt.Fprintf(out, "%s  %-5s %-6s %d found, %d opened, %d resolved  %s\n", r.At.Local().Format("01-02 15:04:05"), r.Kind, state,
					r.Findings, r.Opened, r.Resolved, r.ID)
			}
			if len(args) == 2 {
				return exitErr(ExitError, "no run %s in the history of %s (the newest %d are kept)", args[1], args[0], flow.KeepRuns)
			}
			return nil
		},
	})
	w.AddCommand(defVerbs("watch")...)
	return w
}

// newJob is pw job: standing work with no script, approved as a watch is.
func newJob() *cobra.Command {
	j := &cobra.Command{Use: "job", Short: "Jobs (a goal and a role on a schedule): propose, approve, fire, pause, resume, list"}
	j.AddCommand(&cobra.Command{
		Use: "propose <file>", Short: "Propose a job (a new version if the name exists): the overseer approves it", Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			body, err := os.ReadFile(args[0])
			if err != nil {
				return err
			}
			var d defRow
			if err := do(cmd, http.MethodPost, "/v1/defs", map[string]string{"kind": "job", "body": string(body)}, &d); err != nil {
				return err
			}
			fmt.Fprintf(cmd.OutOrStdout(), "proposed %s v%d; approval asked: the overseer runs pw job approve %s\n", d.Name, d.Version, d.Name)
			return nil
		},
	}, &cobra.Command{
		Use: "list", Short: "The jobs: live or newest version of each", Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			var ds []defRow
			if err := do(cmd, http.MethodGet, "/v1/defs", nil, &ds); err != nil {
				return err
			}
			for _, d := range ds {
				if d.Kind == "job" {
					fmt.Fprintf(cmd.OutOrStdout(), "%-24s v%-3d %s\n", d.Name, d.Version, d.State)
				}
			}
			return nil
		},
	})
	j.AddCommand(defVerbs("job")...)
	return j
}

// defVerbs are a definition's state changes: approve the proposed version, pause, resume, reject.
func defVerbs(kind string) []*cobra.Command {
	state := func(verb string) *cobra.Command {
		var reason string
		c := &cobra.Command{
			Use: verb + " <name>", Short: map[string]string{"pause": "Pause a " + kind + ": its schedule fires no ticks (--reason: shown on the page)",
				"resume": "Resume a paused " + kind, "reject": "Reject the proposed version (its approval is withdrawn)"}[verb],
			Args: cobra.ExactArgs(1),
			RunE: func(cmd *cobra.Command, args []string) error {
				var d defRow
				var body any
				if reason != "" {
					body = map[string]string{"reason": reason}
				}
				if err := do(cmd, http.MethodPost, "/v1/defs/"+kind+"/"+args[0]+"/"+verb, body, &d); err != nil {
					return err
				}
				fmt.Fprintf(cmd.OutOrStdout(), "%s v%d: %s\n", d.Name, d.Version, d.State)
				return nil
			},
		}
		if verb == "pause" {
			c.Flags().StringVar(&reason, "reason", "", "why, in a few words; the Activity tab shows it beside the pause")
		}
		return c
	}
	approve := &cobra.Command{
		Use: "approve <name>", Short: "Approve the proposed version: it then runs on its schedule",
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			var wi watchInfo
			if err := do(cmd, http.MethodGet, "/v1/defs/"+kind+"/"+args[0], nil, &wi); err != nil {
				return err
			}
			var d *defRow
			for i := range wi.Versions {
				if wi.Versions[i].State == "proposed" {
					d = &wi.Versions[i]
					break
				}
			}
			if d == nil {
				return exitErr(ExitError, "no proposed version of %s", args[0])
			}
			if err := do(cmd, http.MethodPost, "/v1/defs/"+kind+"/"+d.Name+"/activate", map[string]any{"version": d.Version}, nil); err != nil {
				return exitErr(ExitStopped, "%v", err)
			}
			fmt.Fprintf(cmd.OutOrStdout(), "%s v%d is active; it runs on its schedule\n", d.Name, d.Version)
			return nil
		},
	}
	fire := &cobra.Command{
		Use: "fire <name>", Short: "Fire the " + kind + "'s schedule now, as at a tick (it must be active, the town running)",
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			var out struct{ Run string }
			if err := do(cmd, http.MethodPost, client.DefControl("fire", kind, args[0]).Path, nil, &out); err != nil {
				return err
			}
			fmt.Fprintf(cmd.OutOrStdout(), "fired %s: run %s\n", args[0], out.Run)
			return nil
		},
	}
	return []*cobra.Command{approve, fire, state("pause"), state("resume"), state("reject")}
}

func when(t *time.Time) string {
	if t == nil {
		return "never"
	}
	return t.Local().Format("2006-01-02 15:04:05")
}

func printTrial(w io.Writer, raw json.RawMessage, tr trialRow) {
	switch {
	case len(raw) == 0 || string(raw) == "null":
		fmt.Fprintln(w, "not tried yet (pw watch trial <name>)")
	case !tr.OK:
		fmt.Fprintf(w, "FAILED: %s\n", tr.Error)
	case tr.Findings == 0:
		fmt.Fprintln(w, "ok, nothing found (nothing is wrong right now)")
	default:
		fmt.Fprintf(w, "ok, %d findings:\n%s\n", tr.Findings, strings.TrimRight(tr.Output, "\n"))
	}
}

// trial starts a trial and waits for it (start-then-poll), up to two minutes.
func trial(cmd *cobra.Command, name string) error {
	var res struct {
		Tick string `json:"tick"`
		Done bool   `json:"done"`
		Def  defRow `json:"def"`
	}
	body := map[string]any{"wait": 25}
	for deadline := time.Now().Add(2 * time.Minute); ; {
		if err := do(cmd, http.MethodPost, "/v1/defs/watch/"+name+"/trial", body, &res); err != nil {
			return err
		}
		if res.Done {
			break
		}
		if time.Now().After(deadline) {
			fmt.Fprintf(cmd.OutOrStdout(), "still running: pw watch trial %s\n", name)
			return exitErr(ExitRunning, "the trial is still running")
		}
		body = map[string]any{"wait": 25, "tick": res.Tick}
	}
	var tr trialRow
	_ = json.Unmarshal(res.Def.Trial, &tr)
	printTrial(cmd.OutOrStdout(), res.Def.Trial, tr)
	if !tr.OK {
		return exitErr(ExitError, "the trial failed")
	}
	fmt.Fprintf(cmd.OutOrStdout(), "approval asked: the overseer runs pw watch approve %s\n", name)
	return nil
}
