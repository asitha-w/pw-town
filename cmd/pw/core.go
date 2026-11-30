package main

import (
	"log/slog"
	"os"
	"os/signal"
	"strconv"
	"syscall"

	"github.com/spf13/cobra"

	"github.com/asitha-w/pw-town/internal/api"
	"github.com/asitha-w/pw-town/internal/town"
)

func newCore() *cobra.Command {
	var c api.CoreConfig
	cmd := &cobra.Command{
		Use:   "core",
		Short: "Run the core: the town's HTTP API and its workflows (the town's own process; started by pw up)",
		Long: "Run the core: ensure the Postgres roles, connect as pw_core, migrate, launch DBOS and serve the API.\n" +
			"Reads town.yaml and its secrets from the town folder (PW_TOWN, default the current folder).\n" +
			"Postgres is PW_DB_HOST:PW_DB_PORT (default 127.0.0.1 and ports.postgres).",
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
			host, port := dbHostPort(cfg)
			c.Dir = dir
			if c.DatabaseURL, err = town.DatabaseURL(dir, "pw_core", host, port); err != nil {
				return exitErr(ExitRefused, "%v", err)
			}
			if c.AdminURL, err = town.DatabaseURL(dir, "postgres", host, port); err != nil {
				return exitErr(ExitRefused, "%v", err)
			}
			if c.Listen == "" {
				c.Listen = envOr("PW_LISTEN", "127.0.0.1:"+strconv.Itoa(cfg.Ports.Core))
			}
			c.Version = version
			c.Log = slog.New(slog.NewTextHandler(cmd.ErrOrStderr(), nil))
			ctx, stop := signal.NotifyContext(cmd.Context(), os.Interrupt, syscall.SIGTERM)
			defer stop()
			return api.RunCore(ctx, c)
		},
	}
	cmd.Flags().StringVar(&c.Listen, "listen", "", "address to listen on (env PW_LISTEN; default 127.0.0.1:<ports.core>)")
	return cmd
}

// dbHostPort is where the town's Postgres is: PW_DB_HOST/PW_DB_PORT inside the town's Docker,
// 127.0.0.1 and ports.postgres on the host.
func dbHostPort(c *town.Config) (string, int) {
	port := c.Ports.Postgres
	if p, err := strconv.Atoi(os.Getenv("PW_DB_PORT")); err == nil {
		port = p
	}
	return envOr("PW_DB_HOST", "127.0.0.1"), port
}

func envOr(name, def string) string {
	if v := os.Getenv(name); v != "" {
		return v
	}
	return def
}
