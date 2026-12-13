package runner

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"syscall"
	"time"

	"github.com/dbos-inc/dbos-transact-golang/dbos"

	"github.com/asitha-w/pw-town/internal/flow"
)

// Watches runs watch scripts for a runner serving the watches queue. A script runs the real tools
// with the town's connections in its environment, as a worker does.
type Watches struct{ Env *Env }

// Register registers the script workflow.
func (w *Watches) Register(ctx dbos.Context) {
	dbos.RegisterWorkflow(ctx, w.script, dbos.WithWorkflowName(flow.WfScript))
}

// script is one step: claim the run's token (held in memory only), check the connections its
// header names, run it, return its raw output. A run recovered after a crash finds its token claimed and fails: watches are cheap
// to run again at the next tick.
func (w *Watches) script(ctx dbos.Context, in flow.WatchRunIn) (flow.WatchRunOut, error) {
	run, _ := dbos.GetWorkflowID(ctx)
	return dbos.RunAsStep(ctx, func(sctx context.Context) (flow.WatchRunOut, error) {
		return w.exec(sctx, run, in), nil
	}, dbos.WithStepName("run"))
}

func (w *Watches) exec(ctx context.Context, run string, in flow.WatchRunIn) flow.WatchRunOut {
	var claim struct {
		Token string `json:"token"`
	}
	if _, err := w.Env.Core.Do(ctx, "POST", "/v1/runs/"+run+"/claim", nil, &claim); err != nil {
		return flow.WatchRunOut{ExitCode: -1, Error: "claim the run's token: " + err.Error()}
	}
	if len(in.Connections) > 0 && !InContainer() {
		// a connection that does not reach its system is the Doctor's to repair, not the watch's to fail on
		for _, line := range Examine(ctx, w.Env.Dir, w.Env.Town, w.Env.Core, "watch:"+in.Name, in.Connections...).Lines {
			if !line.OK {
				return flow.WatchRunOut{ExitCode: -1, Waiting: line.Name, Error: "waiting on connection " + line.Name + ": " + line.Detail}
			}
		}
	}
	dir, err := os.MkdirTemp("", "pw-watch-")
	if err != nil {
		return flow.WatchRunOut{ExitCode: -1, Error: err.Error()}
	}
	defer os.RemoveAll(dir)
	script := filepath.Join(dir, in.Name)
	if err := os.WriteFile(script, []byte(in.Body), 0o644); err != nil {
		return flow.WatchRunOut{ExitCode: -1, Error: err.Error()}
	}
	timeout := time.Duration(in.TimeoutS) * time.Second
	argv := []string{in.Lang, script}
	if InContainer() {
		// the watch uid cannot be signalled by the runner (no CAP_KILL): timeout, as watch, kills
		// the script's whole process group
		argv = append([]string{"timeout", "-s", "KILL", strconv.Itoa(in.TimeoutS)}, argv...)
	}
	cctx, cancel := context.WithTimeout(ctx, timeout+5*time.Second)
	defer cancel()
	c := exec.CommandContext(cctx, argv[0], argv[1:]...)
	c.Dir = dir
	c.Env = append(ShellEnv(w.Env.Dir, w.Env.Town.Held(w.Env.Runner.Name)), "PYTHONDONTWRITEBYTECODE=1", "PW_CORE_URL="+w.Env.Core.URL, "PW_TOKEN="+claim.Token,
		"PW_WATCH_SINCE="+in.Since)
	c.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	c.Cancel = func() error { return syscall.Kill(-c.Process.Pid, syscall.SIGKILL) }
	c.WaitDelay = 2 * time.Second
	stdout := &Capped{Limit: in.MaxOutput + 1}
	stderr := &Capped{Limit: 4000}
	c.Stdout, c.Stderr = stdout, stderr
	if InContainer() {
		AsUser(c, "watch") // not agent: a watch script must not read a step's /proc/<pid>/environ
	}
	start := time.Now()
	err = c.Run()
	out := flow.WatchRunOut{Output: stdout.Buffer.String(), Stderr: stderr.Buffer.String()} // what was kept, no note
	switch {
	case time.Since(start) >= timeout || cctx.Err() != nil:
		out.ExitCode, out.Error = -1, fmt.Sprintf("timed out after %s and was killed", timeout)
	case err != nil && c.ProcessState == nil:
		out.ExitCode, out.Error = -1, err.Error()
	default:
		out.ExitCode = c.ProcessState.ExitCode()
		out.OK = out.ExitCode == 0
	}
	return out
}

// AsAgent runs c as uid agent (agent steps, the Mayor); watch scripts run as uid
// watch, so neither can read the other's environment, which for a step holds the Claude token.
func AsAgent(c *exec.Cmd) { AsUser(c, "agent") }

// AsUser runs c as user: no capabilities, no new privileges, the given env only.
func AsUser(c *exec.Cmd, user string) {
	argv := append([]string{"setpriv", "--reuid=" + user, "--regid=" + user, "--clear-groups", "--no-new-privs",
		"--inh-caps=-all", "--ambient-caps=-all", "--bounding-set=-all", "env", "-i"}, c.Env...)
	argv = append(argv, c.Args...)
	path, _ := exec.LookPath("setpriv")
	c.Path, c.Args, c.Env = path, argv, nil
}
