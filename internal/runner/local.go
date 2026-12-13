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

// Local runs one checked command as a connection of the town on this machine, with no shell, at
// the place town.Workspace checked (none, a session's or the Doctor's call: an empty folder of its
// own, never /tmp, where anyone could leave a repository for git), with that connection's login
// only (ConnectionEnv) and its context added; git as gitEnv says. gh never runs in a worker's
// repository, where the git it starts would read the worker's config and attributes (a filter is a
// program): always in an empty folder, its file options made absolute. It fills the call's output and code.
func Local(ctx context.Context, dir string, c *town.Config, call *client.Call, at town.Place, timeout time.Duration) {
	argv := append([]string{}, call.Argv...)
	if call.Tool == "gh" && at.Dir != "" {
		argv, at = ghFiles(at.Dir, argv), town.Place{}
	}
	if at.Dir == "" {
		empty, err := os.MkdirTemp("", "pw-call-")
		if err != nil {
			empty = filepath.Join(os.DevNull, "no-folder") // the command cannot start, and says so
		}
		defer os.RemoveAll(empty)
		at = town.Place{Dir: empty, Root: empty}
	}
	cn := c.Connections[call.Connection]
	if cn.Context != "" && (cn.Tool == "kubectl" || cn.Tool == "gcx") {
		argv = append(argv, "--context", cn.Context)
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, call.Tool, argv...)
	cmd.Env = append(append(BaseEnv(), ConnectionEnv(dir, call.Connection, cn)...), "NO_COLOR=1")
	if cn.Tool == "gh" {
		cmd.Env = append(cmd.Env, gitEnv(at)...)
	}
	cmd.Dir, cmd.WaitDelay = at.Dir, 2*time.Second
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

// ghFiles makes the files gh's file options name (--body-file, -F, --field key=@file, --input)
// absolute in dir, the folder town.Workspace checked them in.
func ghFiles(dir string, argv []string) []string {
	abs := func(v string) string {
		if k, f, ok := strings.Cut(v, "=@"); ok {
			return k + "=@" + abs1(dir, f)
		}
		return abs1(dir, v)
	}
	for i := 0; i < len(argv); i++ {
		name, v, eq := strings.Cut(argv[i], "=")
		switch {
		case !slices.Contains([]string{"--body-file", "-F", "--field", "--input"}, name):
			if strings.HasPrefix(argv[i], "-F") && len(argv[i]) > 2 {
				argv[i] = "-F" + abs(argv[i][2:])
			}
		case eq:
			argv[i] = name + "=" + abs(v)
		case i+1 < len(argv):
			i++
			argv[i] = abs(argv[i])
		}
	}
	return argv
}

func abs1(dir, f string) string {
	if f == "-" || filepath.IsAbs(f) {
		return f
	}
	return filepath.Join(dir, f)
}

// gitEnv is how the broker runs git, and the git that gh runs, in a repository the worker wrote: no
// repository config may run a program. No system or global config; command-scope config, read after
// the repository's so each value wins, for every key that names a program, and the credential
// helpers reset to gh's alone; GIT_ALLOW_PROTOCOL, which overrides protocol.*.allow and
// remote.*.vcs: https only. Git looks no higher than the work folder (the ceiling is its parent: git
// never searches the ceiling itself), uses a bare repository only where GIT_DIR names it, and
// GIT_DIR is the .git town.Workspace checked, the one repository safe.directory trusts. The
// allow-list of keys in town.Workspace is the first line; this one holds if the worker rewrites
// the config after it.
func gitEnv(at town.Place) []string {
	env := []string{"GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=" + os.DevNull, "GIT_CEILING_DIRECTORIES=" + filepath.Dir(at.Root),
		"GIT_ALLOW_PROTOCOL=https", "GIT_PAGER=cat", "GIT_EDITOR=false", "GIT_SSH_COMMAND=false"}
	kv := append([][2]string{{"safe.bareRepository", "explicit"}, {"credential.helper", ""}}, ghCredential...)
	kv = append(kv, [][2]string{{"core.hooksPath", os.DevNull}, {"core.fsmonitor", "false"}, {"core.sshCommand", "false"},
		{"core.askPass", ""}, {"core.pager", "cat"}, {"core.editor", "false"}, {"core.alternateRefsCommand", ""},
		{"push.gpgSign", "false"}, {"protocol.allow", "never"}, {"protocol.https.allow", "always"},
		{"submodule.recurse", "false"}, {"fetch.recurseSubmodules", "false"}, {"push.recurseSubmodules", "no"}}...)
	if at.Git != "" {
		env = append(env, "GIT_DIR="+at.Git, "GIT_WORK_TREE="+filepath.Dir(at.Git))
		kv = append(kv, [2]string{"safe.directory", filepath.Dir(at.Git)}, [2]string{"safe.directory", at.Git})
	}
	return append(env, gitConfig(kv)...)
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

// ConnectionEnv is where a connection's tool finds its login: that connection's files, never another
// connection's (not ready: a folder that cannot exist). HOME stays the overseer's (BaseEnv).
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
