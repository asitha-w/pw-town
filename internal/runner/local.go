package runner

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"time"

	"github.com/asitha-w/pw-town/internal/api/client"
	"github.com/asitha-w/pw-town/internal/town"
)

// Local runs one command as a connection of the town on this machine: the connections' logins in
// its environment (ShellEnv), the connection's context added for kubectl and gcx. The caller has
// checked the never lists. It fills the call's output and exit code.
func Local(ctx context.Context, dir string, c *town.Config, call *client.Call, timeout time.Duration) {
	argv := append([]string{}, call.Argv...)
	if cn := c.Connections[call.Connection]; cn.Context != "" && (cn.Tool == "kubectl" || cn.Tool == "gcx") {
		argv = append(argv, "--context", cn.Context)
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, call.Tool, argv...)
	cmd.Env, cmd.Dir, cmd.WaitDelay = ShellEnv(dir, c), os.TempDir(), 2*time.Second
	out, errOut := &Capped{Limit: 256 << 10}, &Capped{Limit: 16 << 10}
	cmd.Stdout, cmd.Stderr = out, errOut
	err := cmd.Run()
	code := 0
	var ee *exec.ExitError
	switch {
	case errors.As(err, &ee):
		code = ee.ExitCode()
	case err != nil:
		code = -1
		fmt.Fprintf(errOut, "\n%v", err)
	}
	if ctx.Err() == context.DeadlineExceeded {
		fmt.Fprintf(errOut, "\n[stopped after %s]", timeout)
	}
	call.Decision, call.ExitCode, call.Stdout, call.Stderr = "allowed", &code, out.String(), errOut.String()
}

// BaseEnv is the environment anything a runner executes starts from: an allow-list, never the
// runner's own tokens or database URLs.
func BaseEnv() []string {
	var env []string
	for _, k := range []string{"PATH", "HOME", "LANG", "LC_ALL", "TZ", "USER", "TMPDIR"} {
		if v, ok := os.LookupEnv(k); ok {
			env = append(env, k+"="+v)
		}
	}
	return env
}

// Capped is a buffer that keeps the first Limit bytes and notes what it dropped.
type Capped struct {
	bytes.Buffer
	Limit   int
	dropped int
}

// Write keeps what fits under Limit and counts the rest; it never fails, so a command that prints
// too much is not killed by a broken pipe.
func (c *Capped) Write(p []byte) (int, error) {
	n := len(p)
	if room := c.Limit - c.Len(); room < n {
		c.dropped += n - max(room, 0)
		p = p[:max(room, 0)]
	}
	c.Buffer.Write(p)
	return n, nil
}

// String returns what was kept, with a note of how many bytes were cut.
func (c *Capped) String() string {
	if c.dropped == 0 {
		return c.Buffer.String()
	}
	return c.Buffer.String() + fmt.Sprintf("\n[output cut: %d more bytes]\n", c.dropped)
}
