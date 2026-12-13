package runner

import (
	"context"
	"os"
	"path/filepath"
	"time"

	"github.com/dbos-inc/dbos-transact-golang/dbos"

	"github.com/asitha-w/pw-town/internal/api/client"
	"github.com/asitha-w/pw-town/internal/flow"
	"github.com/asitha-w/pw-town/internal/town"
)

// Calls runs brokered commands for a local runner serving the calls queue: the one place a
// connection's login is used on a model's request.
type Calls struct{ Env *Env }

// Register registers the command workflow.
func (c *Calls) Register(ctx dbos.Context) {
	dbos.RegisterWorkflow(ctx, c.command, dbos.WithWorkflowName(flow.WfCommand))
}

// command runs the call once. A marker in .pw/state/calls is made before the command starts and
// removed in a later step, once DBOS holds the outcome: a step that finds its marker is one a runner
// died in while the command ran, and the command is not run a second time.
func (c *Calls) command(ctx dbos.Context, in flow.CommandIn) (flow.CallOut, error) {
	mark := filepath.Join(c.Env.Dir, town.StateDir, "calls", in.ID)
	out, err := dbos.RunAsStep(ctx, func(sctx context.Context) (flow.CallOut, error) {
		if _, err := os.Stat(mark); err == nil {
			return flow.CallOut{State: "lost", Rule: "the runner stopped while it ran: it may have run, and is not run again"}, nil
		}
		os.MkdirAll(filepath.Dir(mark), 0o700)
		if err := os.WriteFile(mark, nil, 0o600); err != nil {
			return flow.CallOut{}, err
		}
		return c.run(sctx, in), nil
	}, dbos.WithStepName("run"))
	if err != nil {
		return out, err
	}
	_, err = dbos.RunAsStep(ctx, func(context.Context) (bool, error) { return true, os.Remove(mark) }, dbos.WithStepName("done"))
	return out, err
}

func (c *Calls) run(ctx context.Context, in flow.CommandIn) flow.CallOut {
	folder, root, rule := os.TempDir(), "", ""
	if in.Run != "" {
		if folder, root, rule = town.Workspace(filepath.Join(c.Env.Dir, town.WorkDir, in.Run), in.Folder, in.Argv); rule != "" {
			return flow.CallOut{State: "refused", Rule: rule}
		}
		defer town.OpenUp(root)
	}
	call := client.Call{Connection: in.Connection, Tool: in.Argv[0], Argv: in.Argv[1:]}
	Local(ctx, c.Env.Dir, c.Env.Town, &call, folder, root, time.Duration(in.TimeoutS)*time.Second)
	return flow.CallOut{State: "done", ExitCode: call.ExitCode, Stdout: call.Stdout, Stderr: call.Stderr}
}
