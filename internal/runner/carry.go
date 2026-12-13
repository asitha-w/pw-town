package runner

// Carrying calls: a runner that holds connections claims, over the core's API and with its own
// credential, the calls handed to it (docs/design/rings.md), runs each once with that connection's
// login and posts how it went. It never opens the database for this.

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"time"

	"github.com/asitha-w/pw-town/internal/api/client"
	"github.com/asitha-w/pw-town/internal/flow"
	"github.com/asitha-w/pw-town/internal/town"
)

// Carrier carries the calls of one runner. Dir is the town folder of a local runner, whose
// workers' work folders it shares, or a remote runner's own folder (Remote), which shares none.
type Carrier struct {
	Dir    string
	Remote bool
	Held   map[string]town.Connection // the connections whose login is in Dir
	Core   *client.Client             // with the runner's credential
	Log    *slog.Logger
}

// Carry reports the calls its markers say it was running when it stopped as lost, then claims
// and carries calls until ctx ends, each in its own goroutine.
func (c *Carrier) Carry(ctx context.Context) {
	marks, _ := os.ReadDir(filepath.Join(c.Dir, town.StateDir, "calls"))
	for _, m := range marks {
		c.post(ctx, m.Name(), flow.CallOut{State: "lost", Rule: "the runner stopped while it ran: it may have run, and is not run again"})
	}
	for ctx.Err() == nil {
		var h flow.Handoff
		code, err := c.Core.Do(ctx, http.MethodPost, "/v1/runners/self/claim", struct{}{}, &h)
		switch {
		case err != nil:
			c.Log.Warn("claim", "err", err)
			select {
			case <-ctx.Done():
			case <-time.After(3 * time.Second):
			}
		case code == http.StatusOK:
			go c.carry(ctx, h)
		}
	}
}

// carry runs one call once: a marker in .pw/state/calls is made before the command starts and
// removed once the core has its outcome, so a runner that stops in between reports it lost at its
// next start and never runs it a second time.
func (c *Carrier) carry(ctx context.Context, h flow.Handoff) {
	id := h.ID + ".command"
	mark := filepath.Join(c.Dir, town.StateDir, "calls", id)
	os.MkdirAll(filepath.Dir(mark), 0o700)
	if err := os.WriteFile(mark, nil, 0o600); err != nil {
		c.Log.Warn("call marker", "call", h.ID, "err", err)
		return // not run: the core makes it lost when it is due
	}
	if c.post(ctx, id, c.run(ctx, h)) {
		os.Remove(mark)
	}
}

// run is the call in its folder. A local runner runs a worker's call in the worker's work folder;
// a remote runner shares no folder with the agent, so it runs every call in an empty folder of its
// own, deleted after, under the same file checks: no file travels with a call.
func (c *Carrier) run(ctx context.Context, h flow.Handoff) flow.CallOut {
	if _, ok := c.Held[h.Connection]; !ok {
		return flow.CallOut{State: "refused", Rule: "this runner does not hold the connection " + h.Connection}
	} else if err := town.ConnectionFiles(c.Dir, h.Connection, town.Connection{Tool: h.Tool}); err != nil {
		return flow.CallOut{State: "refused", Rule: "connection " + h.Connection + " cannot be used: " + err.Error() + ": pw connection login " + h.Connection}
	}
	var at town.Place
	var rule string
	switch {
	case h.Run != "" && c.Remote:
		empty, err := os.MkdirTemp("", "pw-call-")
		if err != nil {
			return flow.CallOut{State: "refused", Rule: err.Error()}
		}
		defer os.RemoveAll(empty)
		if at, rule = town.Workspace(empty, "", h.Argv); rule != "" {
			return flow.CallOut{State: "refused", Rule: rule + " (this connection is held on another machine, which does not see your work folder)"}
		}
	case h.Run != "":
		if at, rule = town.Workspace(filepath.Join(c.Dir, town.WorkDir, h.Run), h.Folder, h.Argv); rule != "" {
			return flow.CallOut{State: "refused", Rule: rule}
		}
		defer town.OpenUp(at.Root)
	}
	if h.Measure {
		return flow.CallOut{State: "done", Covers: Covers(at, h.Argv)}
	} else if h.Covers != nil { // carried under the overseer's leave: only on what it covers
		if diff := differ(h.Covers, Covers(at, h.Argv)); diff != "" {
			return flow.CallOut{State: "refused", Rule: "not what the overseer gave leave for: " + diff + " changed since. The leave is used up: ask again"}
		}
	}
	cfg := &town.Config{Connections: map[string]town.Connection{h.Connection: {Tool: h.Tool, Context: h.Context}}}
	call := client.Call{Connection: h.Connection, Tool: h.Argv[0], Argv: h.Argv[1:]}
	Local(ctx, c.Dir, cfg, &call, at, time.Duration(h.TimeoutS)*time.Second)
	return flow.CallOut{State: "done", ExitCode: call.ExitCode, Stdout: call.Stdout, Stderr: call.Stderr}
}

// post sends a call's outcome until the core answers it (taken, or too late), for as long as the
// call could still be taken. It reports whether the core answered.
func (c *Carrier) post(ctx context.Context, id string, out flow.CallOut) bool {
	for wait, deadline := time.Second, time.Now().Add(flow.CallQueued+10*time.Minute); time.Now().Before(deadline); wait = min(wait*2, 15*time.Second) {
		var res struct {
			Taken bool `json:"taken"`
		}
		_, err := c.Core.Do(context.WithoutCancel(ctx), http.MethodPost, "/v1/runners/self/handoffs/"+id, out, &res)
		var e *client.Error
		if err == nil || errors.As(err, &e) && e.Status < 500 { // taken, too late, or this runner is revoked: nothing to retry
			if err != nil || !res.Taken {
				c.Log.Warn("outcome not taken", "call", id, "err", err)
			}
			os.Remove(filepath.Join(c.Dir, town.StateDir, "calls", id))
			return true
		}
		c.Log.Warn("post outcome", "call", id, "err", err)
		select {
		case <-ctx.Done(): // stopping: the marker stays, and the next start reports the call lost
			return false
		case <-time.After(wait):
		}
	}
	return false
}
