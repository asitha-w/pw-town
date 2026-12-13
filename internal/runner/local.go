package runner

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/asitha-w/pw-town/internal/api/client"
	"github.com/asitha-w/pw-town/internal/town"
)

// Local runs one checked command as a connection of the town on this machine, with no shell, in
// folder (inside root, a worker's work folder that git does not look above), with that connection's
// login only (ConnectionEnv) and its context added. git runs with hooks off, https only, no config
// but the repository's (checked) and gh's credential helper. It fills the call's output and code.
func Local(ctx context.Context, dir string, c *town.Config, call *client.Call, folder, root string, timeout time.Duration) {
	cn := c.Connections[call.Connection]
	argv := append([]string{}, call.Argv...)
	if cn.Context != "" && (cn.Tool == "kubectl" || cn.Tool == "gcx") {
		argv = append(argv, "--context", cn.Context)
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, call.Tool, argv...)
	cmd.Env = append(append(BaseEnv(), ConnectionEnv(dir, call.Connection, cn)...), "NO_COLOR=1")
	if cn.Tool == "gh" {
		cmd.Env = append(append(cmd.Env, "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL="+os.DevNull, "GIT_CEILING_DIRECTORIES="+root), gitConfig(append(slices.Clone(ghCredential), [2]string{"core.hooksPath", os.DevNull},
			[2]string{"core.fsmonitor", "false"}, [2]string{"protocol.allow", "never"}, [2]string{"protocol.https.allow", "always"},
			[2]string{"safe.directory", "*"}, [2]string{"submodule.recurse", "false"}, [2]string{"core.askPass", ""}))...)
	}
	cmd.Dir, cmd.WaitDelay = folder, 2*time.Second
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
	call.ExitCode, call.Stdout, call.Stderr = &code, out.String(), errOut.String()
}

// ghCredential makes git take the gh connection's login from gh, for github.com only.
var ghCredential = [][2]string{{"credential.https://github.com.helper", ""}, {"credential.https://github.com.helper", "!gh auth git-credential"}}

// gitConfig is git config given through the environment (it comes before the repository's own).
func gitConfig(kv [][2]string) []string {
	env := []string{fmt.Sprintf("GIT_CONFIG_COUNT=%d", len(kv))}
	for i, p := range kv {
		env = append(env, fmt.Sprintf("GIT_CONFIG_KEY_%d=%s", i, p[0]), fmt.Sprintf("GIT_CONFIG_VALUE_%d=%s", i, p[1]))
	}
	return env
}

// ConnectionEnv is where a connection's tool finds its login: that connection's files only, never
// another's or the overseer's own; one whose login is not ready, a folder that cannot exist.
func ConnectionEnv(dir, name string, cn town.Connection) []string {
	base := map[bool]string{true: filepath.Join(dir, town.ConnectionDir(name)), false: filepath.Join(os.DevNull, "no-login")}[town.ConnectionFiles(dir, name, cn) == nil]
	switch cn.Tool {
	case "kubectl":
		return []string{"KUBECONFIG=" + filepath.Join(base, "kubeconfig")}
	case "az":
		return []string{"AZURE_CONFIG_DIR=" + filepath.Join(base, "azure"), "AZURE_EXTENSION_USE_DYNAMIC_INSTALL=no"}
	case "gh":
		return append([]string{"GH_CONFIG_DIR=" + filepath.Join(base, "gh"), "GH_PROMPT_DISABLED=1", "GIT_TERMINAL_PROMPT=0", "DBUS_SESSION_BUS_ADDRESS=unix:path=/dev/null"}, gitConfig(ghCredential)...)
	case "gcx":
		return []string{"GCX_CONFIG=" + filepath.Join(base, town.ConnectionFile("gcx"))}
	}
	return nil
}

// ShellEnv is a watch script's environment: a bare one with the login of every connection this
// runner holds where its tool looks for it. Watch scripts are text the overseer approved, run with
// no model.
func ShellEnv(dir string, held map[string]town.Connection) []string {
	env := BaseEnv()
	var kube []string
	for _, name := range slices.Sorted(maps.Keys(held)) {
		for _, e := range ConnectionEnv(dir, name, held[name]) {
			if k, ok := strings.CutPrefix(e, "KUBECONFIG="); ok {
				kube = append(kube, k)
			} else {
				env = append(env, e)
			}
		}
	}
	return append(env, "KUBECONFIG="+strings.Join(kube, ":"), "NO_COLOR=1")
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
