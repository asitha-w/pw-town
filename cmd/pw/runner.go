package main

import (
	"errors"
	"fmt"
	"log/slog"
	"os"
	"os/signal"
	"slices"
	"strconv"
	"syscall"

	"github.com/spf13/cobra"

	"github.com/asitha-w/pw-town/internal/runner"
	"github.com/asitha-w/pw-town/internal/town"
)

func newRunner() *cobra.Command {
	var name string
	cmd := &cobra.Command{
		Use:   "runner --name <runner>",
		Short: "Run one runner instance (the town's own process; started by pw up)",
		Long: "Run one instance of a runner from town.yaml: check it (its entry in town.yaml, the connections' login files),\n" +
			"launch DBOS on exactly the queues it serves, and heartbeat to the core. PW_RUNNER_INDEX picks the\n" +
			"instance; PW_CORE_URL, PW_DB_HOST and PW_DB_PORT are set inside the town's Docker.",
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			dir, err := town.Find(".")
			if err != nil {
				return exitErr(ExitRefused, "%v", err)
			}
			cfg, err := town.Load(dir)
			if err != nil {
				return exitErr(ExitRefused, "%v", err)
			}
			o, err := runner.LocalOptions(dir, cfg)
			if err != nil {
				return exitErr(ExitRefused, "%v", err)
			}
			if host, port := dbHostPort(cfg); host != "127.0.0.1" || port != cfg.Ports.Postgres {
				if o.DatabaseURL, err = town.DatabaseURL(dir, "pw_dbos", host, port); err != nil {
					return exitErr(ExitRefused, "%v", err)
				}
			}
			o.CoreURL = envOr("PW_CORE_URL", o.CoreURL)
			o.Name, o.Version = name, version
			o.Index, _ = strconv.Atoi(os.Getenv("PW_RUNNER_INDEX"))
			o.Log = slog.New(slog.NewTextHandler(cmd.ErrOrStderr(), nil)).With("runner", name)
			o.Work = runnerWork
			ctx, stop := signal.NotifyContext(cmd.Context(), os.Interrupt, syscall.SIGTERM)
			defer stop()
			err = runner.Run(ctx, o)
			var re *runner.ErrRefused
			if errors.As(err, &re) {
				return exitErr(ExitRefused, "%v", err)
			}
			return err
		},
	}
	cmd.Flags().StringVar(&name, "name", "", "the runner's name in town.yaml")
	cmd.MarkFlagRequired("name")
	return cmd
}

// newRestartRunner is pw config restart-runner: a local runner restarted, beside the other commands
// that change the town's runners.
func newRestartRunner() *cobra.Command {
	return &cobra.Command{
		Use: "restart-runner <name>", Short: "Restart a local runner (its launchd/systemd service, or its process)",
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			dir, c, err := loadTown()
			if err != nil {
				return err
			}
			i := slices.IndexFunc(c.Runners, func(r town.Runner) bool { return r.Name == args[0] })
			if i < 0 || c.Runners[i].Where != "local" {
				return exitErr(ExitError, "no local runner %q in town.yaml (docker runners: pw config apply)", args[0])
			}
			r := c.Runners[i]
			pw, _ := os.Executable()
			if err := c.StartLocal(dir, pw, r); err != nil {
				return err
			}
			fmt.Fprintf(cmd.OutOrStdout(), "restarted local runner %s\n", r.Name)
			return nil
		},
	}
}
