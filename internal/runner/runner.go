package runner

import (
	"context"
	"errors"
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
	Dir      string
	Town     *town.Config
	Runner   town.Runner
	Executor string // this runner's DBOS executor id: the one its runs' claims name
	Core     *client.Client
	Log      *slog.Logger
}

// Claim is a run's token, from the core: the claim names this executor, which the core checks
// against the one DBOS gave the run, once per attempt.
func (e *Env) Claim(ctx context.Context, run string) (string, error) {
	var claim struct {
		Token string `json:"token"`
	}
	_, err := e.Core.Do(ctx, "POST", "/v1/runs/"+run+"/claim", map[string]string{"executor": e.Executor}, &claim)
	return claim.Token, err
}

// Run checks, launches DBOS on the runner's queues but calls (watch scripts, agent steps), carries
// calls over the API with the runner's credential when it serves calls (carry.go), heartbeats, and
// serves until ctx ends.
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
	env := &Env{Dir: o.Dir, Town: c, Runner: r, Executor: execID, Core: client.New(o.CoreURL, o.Token), Log: o.Log}
	if queues := slices.DeleteFunc(slices.Clone(r.Serves), func(q string) bool { return q == flow.QueueCalls }); len(queues) > 0 {
		f, err := flow.Launch(ctx, flow.Options{ExecutorID: execID, DatabaseURL: o.DatabaseURL,
			Listen: queues, Town: c, Logger: o.Log, Register: func(d dbos.Context) {
				if slices.Contains(r.Serves, flow.QueueWatches) {
					(&Watches{Env: env}).Register(d)
				}
				if o.Work != nil {
					o.Work(d, env)
				}
			}})
		if err != nil {
			return err
		}
		defer f.Shutdown()
	}
	if slices.Contains(r.Serves, flow.QueueCalls) {
		cred, err := Enroll(ctx, o.Dir, r.Name, o.CoreURL)
		if err != nil {
			return err
		}
		go (&Carrier{Dir: o.Dir, Held: c.Held(r.Name), Core: client.New(o.CoreURL, cred), Log: o.Log}).Carry(ctx)
	}
	hb := client.Heartbeat{ID: execID, Name: r.Name, Where: r.Where, Serves: r.Serves, Version: o.Version, StartedAt: time.Now().UTC()}
	o.Log.Info("runner up", "name", r.Name, "executor", execID, "serves", strings.Join(r.Serves, ","))
	if r.Where == "local" { // connections live on this machine, so the Doctor does too
		go doctorRounds(ctx, env, o.Log)
	}
	beat(ctx, env.Core, hb, o.Log)
	return nil
}

// beat heartbeats every 15 s until ctx ends.
func beat(ctx context.Context, core *client.Client, hb client.Heartbeat, log *slog.Logger) {
	t := time.NewTicker(15 * time.Second)
	defer t.Stop()
	for {
		bctx, cancel := context.WithTimeout(ctx, 10*time.Second)
		if _, err := core.Do(bctx, "POST", "/v1/runners/heartbeat", hb, nil); err != nil && ctx.Err() == nil {
			log.Warn("heartbeat", "err", err)
		}
		cancel()
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

// Enroll is a local runner's credential, from its file, or, when it has none, from the same
// exchange a remote runner makes: the session (whose token is on this machine) issues a
// registration token for it and the runner joins with it. A revoked credential is not replaced:
// the overseer removes its file to enrol it again.
func Enroll(ctx context.Context, dir, name, coreURL string) (string, error) {
	if cred, err := town.ReadSecret(dir, town.CredentialFile(name)); err == nil && cred != "" {
		return cred, nil
	}
	session, err := town.ReadSecret(dir, town.TokenFile("session"))
	if err != nil {
		return "", refuse("runner %s has no credential and no session token to enrol it with: %v", name, err)
	}
	var inv client.Invite
	var joined client.Joined
	for {
		_, err = client.New(coreURL, session).Do(ctx, "POST", "/v1/runners/"+name+"/invite", nil, &inv)
		if err == nil {
			_, err = client.New(coreURL, "").Do(ctx, "POST", "/v1/runners/join", map[string]string{"token": inv.Token}, &joined)
		}
		var e *client.Error
		if err == nil || errors.As(err, &e) || ctx.Err() != nil { // a refusal is final; an unreachable core is tried again
			break
		}
		time.Sleep(2 * time.Second)
	}
	if err != nil {
		return "", fmt.Errorf("enrol runner %s: %w", name, err)
	}
	return joined.Credential, town.WriteSecret(dir, town.CredentialFile(name), joined.Credential)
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
