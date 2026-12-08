package main

// The kill switch: pw stop, pw start.

import (
	"fmt"
	"net/http"

	"github.com/spf13/cobra"
)

func newStop() *cobra.Command {
	var all bool
	cmd := &cobra.Command{
		Use:   "stop [--all]",
		Short: "The kill switch: stop all agents now (running investigations end, running steps are killed, watch ticks pause)",
		Long: "Running investigations end as stopped (kill-switch) and their Threads go back to open; every running or\n" +
			"parked agent step is cancelled and its claude killed within seconds; watch ticks are skipped; no new step\n" +
			"starts. Your own pw x calls still work unless --all. pw start undoes it; stopped investigations stay\n" +
			"stopped (pw thread reinvestigate <thread>).",
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			var out map[string]any
			if err := do(cmd, http.MethodPost, "/v1/stop", map[string]bool{"all": all}, &out); err != nil {
				return err
			}
			fmt.Fprintf(cmd.OutOrStdout(), "stopped: %v investigations ended, %v workflows cancelled. Undo: pw start\n", out["investigations"], out["cancelled"])
			return nil
		},
	}
	cmd.Flags().BoolVar(&all, "all", false, "refuse your session's own tool calls too")
	return cmd
}

func newStart() *cobra.Command {
	return &cobra.Command{
		Use: "start", Short: "Turn the kill switch off: watch ticks run and new steps start again", Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if err := do(cmd, http.MethodPost, "/v1/start", nil, nil); err != nil {
				return err
			}
			fmt.Fprintln(cmd.OutOrStdout(), "started")
			return nil
		},
	}
}

// newClear is pw clear: the town's work state goes, what you set up stays.
func newClear() *cobra.Command {
	var yes bool
	cmd := &cobra.Command{
		Use:   "clear [--yes]",
		Short: "Clear the town's work: Threads, investigations and the inbox. Knowledge, roles, agreements, watches and settings stay",
		Long: "Removes every inbox item, every Thread (the town's own health and watch Threads stay, emptied), every\n" +
			"investigation with its plans and tasks, and what each watch last saw, so a finding that still holds opens a\n" +
			"Thread again at the watch's next run. Town knowledge, roles, agreements, watches, settings and the record of\n" +
			"commands and spend are not touched. Without --yes it only says what would go. With --yes the town must be\n" +
			"stopped first (pw stop), and nothing brings the cleared work back.",
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			out := map[string]int64{}
			if err := do(cmd, http.MethodPost, "/v1/clear", map[string]bool{"yes": yes}, &out); err != nil {
				return err
			}
			verb := "would clear"
			if yes {
				verb = "cleared"
			}
			for _, k := range []string{"inbox items", "threads", "investigations", "plans", "tasks", "watch states", "watch runs", "short ids"} {
				fmt.Fprintf(cmd.OutOrStdout(), "%s %d %s\n", verb, out[k], k)
			}
			if !yes {
				fmt.Fprintln(cmd.OutOrStdout(), "Nothing was changed. To do it: pw stop, pw clear --yes, pw start")
			}
			return nil
		},
	}
	cmd.Flags().BoolVar(&yes, "yes", false, "do it (the town must be stopped)")
	return cmd
}
