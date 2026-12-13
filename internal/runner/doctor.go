package runner

import (
	"context"
	"log/slog"
	"net/http"
	"os"
	"time"

	"github.com/asitha-w/pw-town/internal/api/client"
	"github.com/asitha-w/pw-town/internal/doctor"
	"github.com/asitha-w/pw-town/internal/town"
)

// AsConnection runs the Doctor's checks: one command as a connection of the town on this machine.
func AsConnection(dir string, c *town.Config) doctor.Exec {
	return func(ctx context.Context, connection string, argv []string) (string, string, int) {
		call := client.Call{Connection: connection, Tool: argv[0], Argv: argv[1:]}
		Local(ctx, dir, c, &call, os.TempDir(), "", 30*time.Second)
		return call.Stdout, call.Stderr, *call.ExitCode
	}
}

// Examine is one run of the Doctor on this machine, reported to the core. With no connections
// named it is a full run: the town's checks and every connection. With some named it checks only
// those, as a watch's tick does before its script runs. The report is returned even when the core
// could not take it.
func Examine(ctx context.Context, dir string, c *town.Config, core *client.Client, cause string, connections ...string) client.HealthReport {
	var lines []client.Health
	full := len(connections) == 0
	if full {
		lines = doctor.Town(dir, c, doctor.Problems(ctx, dir, c, core))
	}
	lines = append(lines, doctor.Connections(ctx, dir, c, connections, full, AsConnection(dir, c))...)
	report := doctor.Report(cause, lines)
	if core != nil {
		rctx, cancel := context.WithTimeout(ctx, 10*time.Second)
		defer cancel()
		var stored struct {
			ID string `json:"id"`
		}
		if _, err := core.Do(rctx, http.MethodPost, "/v1/health", report, &stored); err == nil {
			report.ID = stored.ID
		}
	}
	return report
}

// doctorRounds runs the Doctor when the runner starts and every hour after, until ctx ends.
func doctorRounds(ctx context.Context, env *Env, log *slog.Logger) {
	cause := "start"
	for {
		report := Examine(ctx, env.Dir, env.Town, env.Core, cause)
		log.Info("doctor", "cause", cause, "state", report.State, "checks", report.Checks, "failing", report.Failing, "repaired", report.Repaired)
		cause = "hourly"
		select {
		case <-ctx.Done():
			return
		case <-time.After(time.Hour):
		}
	}
}
