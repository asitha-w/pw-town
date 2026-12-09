package main

import (
	"cmp"
	"fmt"

	"github.com/spf13/cobra"

	"github.com/asitha-w/pw-town/internal/doctor"
	"github.com/asitha-w/pw-town/internal/runner"
	"github.com/asitha-w/pw-town/internal/town"
)

func newDoctor() *cobra.Command {
	return &cobra.Command{
		Use:   "doctor",
		Short: "The town's health check: this machine, the town, and each connection, repaired where it can be",
		Long: "Run the Doctor now, on this machine. Outside a town it checks that this machine can run one (Docker,\n" +
			"Compose, claude). In a town it also checks the town (core, database, runners, queues, watches, spend,\n" +
			"disk) and each connection: that it logs in and reaches its system. A connection whose check fails and\n" +
			"that has a repair: command in town.yaml is repaired once and checked again. The run is kept as a health\n" +
			"report (the Health tab). The same run happens by itself when the town starts and every hour, and before\n" +
			"a watch ticks for the connections that watch names. Exits 1 when a check fails.",
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			out := cmd.OutOrStdout()
			dir, err := town.Find(".")
			if err != nil { // no town here: only what a town needs from this machine
				return printHealth(out, doctor.Town("", nil, nil))
			}
			cfg, err := town.Load(dir)
			if err != nil {
				return err
			}
			core, _ := coreClient()
			report := runner.Examine(cmd.Context(), dir, cfg, core, "asked")
			fmt.Fprintf(out, "%s · %s · %d checks, %d failing, %d repaired%s\n\nThe town\n", cfg.Name, report.State, report.Checks, report.Failing,
				report.Repaired, map[bool]string{true: " · report " + report.ID}[report.ID != ""])
			townErr := printHealth(out, section(report.Lines, "town"))
			fmt.Fprintln(out, "\nConnections")
			return cmp.Or(printHealth(out, section(report.Lines, "connection")), townErr)
		},
	}
}
