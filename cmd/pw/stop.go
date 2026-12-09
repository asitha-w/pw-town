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
		Short: "The kill switch: stop all agents now (runs are killed, no new run starts, watch ticks pause)",
		Long: "Every agent run is cancelled and its claude killed within seconds; no new run starts and watch ticks are\n" +
			"skipped. The Works stay: each holds where it is and goes on after pw start, running again the steps whose\n" +
			"runs were killed. To end one Work: pw work stop. Your own pw x calls still work unless --all.",
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			var out map[string]any
			if err := do(cmd, http.MethodPost, "/v1/stop", map[string]bool{"all": all}, &out); err != nil {
				return err
			}
			fmt.Fprintf(cmd.OutOrStdout(), "stopped: %v runs killed, %v Works held. Undo: pw start\n", out["runs"], out["works"])
			return nil
		},
	}
	cmd.Flags().BoolVar(&all, "all", false, "refuse your session's own tool calls too")
	return cmd
}

func newStart() *cobra.Command {
	return &cobra.Command{
		Use: "start", Short: "Turn the kill switch off: the Works go on where they held, watch ticks run again", Args: cobra.NoArgs,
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
		Short: "Clear the town's work: every Work is stopped and the inbox emptied. Knowledge, roles, agreements, watches and settings stay",
		Long: "Stops every Work (as pw work stop: its record stays, it writes no knowledge), so its waits leave the inbox;\n" +
			"clears each watch's backoff and the ids of Works, runs and items. A finding that still holds starts a Work\n" +
			"again at its watch's next run. Town knowledge, roles, agreements, watches, settings and town.record are not\n" +
			"touched. Without --yes it only says what would go. With --yes the town must be stopped first (pw stop).",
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
			for _, k := range []string{"works", "watch backoffs", "ids"} {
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
