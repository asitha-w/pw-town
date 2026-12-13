package runner

import (
	"context"
	"fmt"
	"log/slog"
	"os"
	"slices"
	"strings"
	"time"

	"github.com/dbos-inc/dbos-transact-golang/dbos"

	"github.com/asitha-w/pw-town/internal/api/client"
	"github.com/asitha-w/pw-town/internal/flow"
	"github.com/asitha-w/pw-town/internal/town"
)

// Options start one runner instance.
type Options struct {
	Dir         string // the town folder (mounted read-only in a docker runner)
	Name        string
	Index       int    // PW_RUNNER_INDEX: which executor id of the runner this instance is
	DatabaseURL string // as pw_dbos (never the core role)
	CoreURL     string
	Token       string // the runner token; held in memory only
	Version     string
	Log         *slog.Logger
	Pw          string // the pw binary watch scripts' tool shims run; default: this executable
	// Work registers the town-app workflows this runner serves (steps, watch runs); pw runner
	// sets it. Nil registers none.
	Work func(dbos.Context, *Env)
}

// Env is what a running runner shares with the work it registers.
type Env struct {
	Dir    string
	Town   *town.Config
	Runner town.Runner
	Core   *client.Client
	Log    *slog.Logger
}

// Run checks, launches DBOS on exactly the runner's queues, heartbeats, and serves until ctx ends.
func Run(ctx context.Context, o Options) error {
	c, err := town.Load(o.Dir)
	if err != nil {
		return refuse("%v", err)
	}
	r, execID, err := Check(o.Dir, c, o.Name, o.Index)
	if err != nil {
		return err
	}
	if strings.Contains(o.DatabaseURL, "//pw_core:") {
		return refuse("a runner never connects as pw_core")
	}
	if o.Log == nil {
		o.Log = slog.New(slog.NewTextHandler(os.Stderr, nil))
	}
	env := &Env{Dir: o.Dir, Town: c, Runner: r, Core: client.New(o.CoreURL, o.Token), Log: o.Log}
	f, err := flow.Launch(ctx, flow.Options{ExecutorID: execID, DatabaseURL: o.DatabaseURL,
		Listen: r.Serves, Town: c, Logger: o.Log, Register: func(d dbos.Context) {
			if slices.Contains(r.Serves, flow.QueueWatches) {
				(&Watches{Env: env}).Register(d)
			}
			if slices.Contains(r.Serves, flow.QueueCalls) {
				(&Calls{Env: env}).Register(d)
			}
			if o.Work != nil {
				o.Work(d, env)
			}
		}})
	if err != nil {
		return err
	}
	defer f.Shutdown()
	hb := client.Heartbeat{ID: execID, Name: r.Name, Where: r.Where, Serves: r.Serves,
		Version: o.Version, StartedAt: time.Now().UTC()}
	o.Log.Info("runner up", "name", r.Name, "executor", execID, "serves", strings.Join(r.Serves, ","))
	beat := func() {
		bctx, cancel := context.WithTimeout(ctx, 10*time.Second)
		defer cancel()
		if _, err := env.Core.Do(bctx, "POST", "/v1/runners/heartbeat", hb, nil); err != nil {
			o.Log.Warn("heartbeat", "err", err)
		}
	}
	beat()
	if r.Where == "local" { // connections live on this machine, so the Doctor does too
		go doctorRounds(ctx, env, o.Log)
	}
	t := time.NewTicker(15 * time.Second)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return nil
		case <-t.C:
			beat()
		}
	}
}

// LocalOptions fills Options for a runner on the overseer's machine from the town folder.
func LocalOptions(dir string, c *town.Config) (Options, error) {
	url, err := town.DatabaseURL(dir, "pw_dbos", "127.0.0.1", c.Ports.Postgres)
	if err != nil {
		return Options{}, err
	}
	tok, err := town.ReadSecret(dir, town.TokenFile("runner"))
	if err != nil {
		return Options{}, err
	}
	return Options{Dir: dir, DatabaseURL: url, CoreURL: fmt.Sprintf("http://127.0.0.1:%d", c.Ports.Core), Token: tok}, nil
}
