package main

import (
	"cmp"
	"context"
	"fmt"
	"io"
	"net/http"
	"time"

	"github.com/spf13/cobra"

	"github.com/asitha-w/pw-town/internal/doctor"
	"github.com/asitha-w/pw-town/internal/runner"
	"github.com/asitha-w/pw-town/internal/town"
)

// problems is every problem seen now, from the town folder and, when the core answers, from it.
func problems(ctx context.Context, dir string, c *town.Config) []town.Issue {
	core, _ := coreClient()
	return doctor.Issues(ctx, dir, c, core)
}

func printIssues(w io.Writer, is []town.Issue) {
	if len(is) == 0 {
		fmt.Fprintln(w, "No problems found.")
		return
	}
	for _, i := range is {
		fmt.Fprintf(w, "%-8s %s: %s\n         seen: %s\n         fix (%s): %s\n", i.Severity, i.ID, i.Title, i.Evidence, i.Class, i.Fix)
	}
}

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

// fetchStatus is "<name> · <n> need you · <m> threads open · $x today" from the Town Hall snapshot,
// or "<name> · town down".
func fetchStatus(ctx context.Context, c *town.Config) string {
	var th struct {
		Town struct {
			NeedYou int     `json:"need_you"`
			Threads int     `json:"threads_live"`
			Today   float64 `json:"today_usd"`
		} `json:"town"`
	}
	cl, err := coreClient()
	if err == nil {
		_, err = cl.Do(ctx, http.MethodGet, "/v1/townhall", nil, &th)
	}
	if err != nil {
		return c.Name + " · town down"
	}
	return fmt.Sprintf("%s · %d need you · %d threads live · $%.2f today", c.Name, th.Town.NeedYou, th.Town.Threads, th.Town.Today)
}

func newStatus() *cobra.Command {
	return &cobra.Command{
		Use:   "status",
		Short: "The town in one line: what needs you, open Threads, today's spend",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			_, c, err := loadTown()
			if err != nil {
				return err
			}
			ctx, cancel := context.WithTimeout(cmd.Context(), 10*time.Second)
			defer cancel()
			fmt.Fprintln(cmd.OutOrStdout(), fetchStatus(ctx, c))
			return nil
		},
	}
}
