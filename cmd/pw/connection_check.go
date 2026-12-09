package main

import (
	"cmp"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"

	"github.com/spf13/cobra"

	"github.com/asitha-w/pw-town/internal/api/client"
	"github.com/asitha-w/pw-town/internal/runner"
)

func newConnectionList() *cobra.Command {
	var all, asJSON bool
	cmd := &cobra.Command{
		Use:   "list [--all]",
		Short: "Each connection by id (connection-3): what it reaches, its health, its agreement and the commands run under it",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			var conns []client.Connection
			if err := do(cmd, http.MethodGet, "/v1/connections", nil, &conns); err != nil {
				return err
			}
			if asJSON {
				return json.NewEncoder(cmd.OutOrStdout()).Encode(conns)
			}
			for _, c := range conns {
				if c.State != "active" && !all {
					continue
				}
				health := "not checked yet (pw doctor)"
				if c.Health != nil {
					health = healthWord(*c.Health) + " · " + c.Health.Detail
				}
				fmt.Fprintf(cmd.OutOrStdout(), "%-4s %-8s %s · %s · %s · %d commands, %d stopped in 7 days\n     health: %s\n     agreed: %s\n     never:  %s\n",
					c.ID, c.State, cmp.Or(c.Label, c.Target, c.Name), c.Name, c.Tool, c.Calls7d, c.Refused7d, health, c.Agreement, strings.Join(c.Never, "; "))
			}
			return nil
		},
	}
	cmd.Flags().BoolVar(&all, "all", false, "also the revoked agreements")
	cmd.Flags().BoolVar(&asJSON, "json", false, "print JSON")
	return cmd
}

func newConnectionCheck() *cobra.Command {
	var asJSON bool
	cmd := &cobra.Command{
		Use:   "check [name]",
		Short: "Check that each connection (or one) logs in and reaches its system now, repairing it when it can",
		Long: "The Doctor's connection checks, on this machine: the login files, then a fixed read-only command per tool\n" +
			"(kubectl auth whoami, az account show, gh auth status, gcx datasources list) or the connection's own\n" +
			"check: from town.yaml. When the check fails and the connection has a repair: command, the repair is run\n" +
			"once and the check again. A kubectl login that can write is flagged: only its agreement keeps a worker\n" +
			"from writing. Exits 1 when a check fails.",
		Args: cobra.MaximumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			dir, cfg, err := loadTown()
			if err != nil {
				return err
			}
			if len(args) == 1 {
				if _, ok := cfg.Connections[args[0]]; !ok {
					return exitErr(ExitError, "no connection named %s (pw connection list)", args[0])
				}
			}
			core, _ := coreClient() // the town may be down: the checks still run
			report := runner.Examine(cmd.Context(), dir, cfg, core, "asked", args...)
			if len(args) == 0 { // Examine with no name is a full run: keep the connections
				report.Lines = section(report.Lines, "connection")
			}
			if asJSON {
				return json.NewEncoder(cmd.OutOrStdout()).Encode(report.Lines)
			}
			return printHealth(cmd.OutOrStdout(), report.Lines)
		},
	}
	cmd.Flags().BoolVar(&asJSON, "json", false, "print JSON")
	return cmd
}

// section keeps the lines of one section of a health report.
func section(lines []client.Health, name string) []client.Health {
	var out []client.Health
	for _, line := range lines {
		if line.Section == name {
			out = append(out, line)
		}
	}
	return out
}

// healthWord is a check's state as one word.
func healthWord(line client.Health) string {
	switch {
	case line.Repair == "repaired":
		return "repaired"
	case line.OK:
		return "ok"
	}
	return cmp.Or(line.Severity, "failing")
}

// printHealth prints one line per check, and under a failing one its repair and its fix. It
// returns exit 1 when a check failed.
func printHealth(w io.Writer, lines []client.Health) error {
	failed := false
	if len(lines) == 0 {
		fmt.Fprintln(w, "none")
	}
	for _, line := range lines {
		fmt.Fprintf(w, "%-8s %-22s %s\n", healthWord(line), line.Name, line.Detail)
		if line.Repair != "" && line.Repair != "repaired" {
			fmt.Fprintf(w, "         repair %s\n", line.Repair)
		}
		if !line.OK {
			failed = true
			fmt.Fprintf(w, "         fix: %s\n", line.Fix)
		}
	}
	if failed {
		return exitErr(ExitError, "")
	}
	return nil
}
