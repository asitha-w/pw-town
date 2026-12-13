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
	var name, folder, joinDir string
	cmd := &cobra.Command{
		Use:   "runner --name <runner> | --dir <runner folder>",
		Short: "Run one runner instance (the town's own process; started by pw up, or by you on a remote runner's machine)",
		Long: "Run one instance of a runner from town.yaml: check it (its entry in town.yaml, the connections' login files),\n" +
			"launch DBOS on the queues it serves but calls, carry calls over the API with its credential, and\n" +
			"heartbeat to the core. PW_RUNNER_INDEX picks the instance; PW_CORE_URL, PW_DB_HOST and PW_DB_PORT are\n" +
			"set inside the town's Docker. With --dir, a remote runner (pw runner join made the folder): the API only.",
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			ctx, stop := signal.NotifyContext(cmd.Context(), os.Interrupt, syscall.SIGTERM)
			defer stop()
			if folder != "" {
				return runnerExit(runner.RunRemote(ctx, folder, version, slog.New(slog.NewTextHandler(cmd.ErrOrStderr(), nil))))
			}
			if name == "" {
				return exitErr(ExitError, "pw runner takes --name (a runner of this town folder) or --dir (a remote runner's folder)")
			}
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
			os.WriteFile(buildStamp(dir, name), []byte(build()), 0o644) // what pw up compares its own build with
			o.Index, _ = strconv.Atoi(os.Getenv("PW_RUNNER_INDEX"))
			o.Log = slog.New(slog.NewTextHandler(cmd.ErrOrStderr(), nil)).With("runner", name)
			o.Work = runnerWork
			return runnerExit(runner.Run(ctx, o))
		},
	}
	cmd.Flags().StringVar(&name, "name", "", "the runner's name in town.yaml")
	cmd.Flags().StringVar(&folder, "dir", "", "a remote runner's folder")
	join := &cobra.Command{
		Use:   "join --url <town URL> --token <registration token> [--dir <folder>]",
		Short: "Make this machine a remote runner of a town: exchange a registration token for the runner's credential",
		Long: "Exchange the registration token (pw config runner-token, in the town folder) for the runner's own credential,\n" +
			"kept in the folder (default: this one) with the town's URL. Then log in the connections it holds there\n" +
			"(pw connection add|login, in the folder) and run it: pw runner --dir <folder>. The URL is https, or on this machine.",
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			url, _ := cmd.Flags().GetString("url")
			tok, _ := cmd.Flags().GetString("token")
			f, err := runner.Join(cmd.Context(), joinDir, url, tok)
			if err != nil {
				return runnerExit(err)
			}
			fmt.Fprintf(cmd.OutOrStdout(), "This folder is runner %s of %s. Next: pw connection add|login here for each connection it holds, then pw runner --dir %s\n", f.Runner, f.URL, joinDir)
			return nil
		},
	}
	join.Flags().String("url", "", "the town's URL (https, or http on this machine)")
	join.Flags().String("token", "", "the registration token")
	join.Flags().StringVar(&joinDir, "dir", ".", "the runner's folder")
	join.MarkFlagRequired("url")
	join.MarkFlagRequired("token")
	cmd.AddCommand(join)
	return cmd
}

// runnerExit maps a runner's start-up refusal to exit code 2.
func runnerExit(err error) error {
	var re *runner.ErrRefused
	if errors.As(err, &re) {
		return exitErr(ExitRefused, "%v", err)
	}
	return err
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
