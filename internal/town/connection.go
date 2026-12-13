package town

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"time"
)

// ConnectionFile is the login a connection's tool needs, relative to its ConnectionDir: what the
// runner checks at start and points the tool at.
func ConnectionFile(tool string) string {
	return map[string]string{"kubectl": "kubeconfig", "az": "azure", "gh": "gh/hosts.yml", "gcx": "gcx/config.yaml"}[tool]
}

// KubeconfigFor is a minified, flattened kubeconfig of one context of the overseer's kubeconfig,
// and the exec plugin it calls, if any.
func KubeconfigFor(kctx string) ([]byte, string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, "kubectl", "config", "view", "--minify", "--flatten", "--raw", "--context", kctx).Output()
	if err != nil {
		return nil, "", fmt.Errorf("kubectl config view --context %s: %v", kctx, err)
	}
	plugin := ""
	if m := regexp.MustCompile(`(?m)^\s+command:\s*(\S+)`).FindSubmatch(out); m != nil {
		plugin = string(m[1])
	}
	return out, plugin, nil
}

// GcxConfigFor is the overseer's gcx config cut down to one context, its token included.
func GcxConfigFor(gctx string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, "gcx", "config", "view", "--minify", "--raw", "-o", "yaml", "--context", gctx).Output()
	if err != nil {
		return nil, fmt.Errorf("gcx config view --context %s: %v", gctx, err)
	}
	if i := bytes.Index(out, []byte("contexts:")); i > 0 {
		out = out[i:] // gcx may print a hint line first
	}
	return out, nil
}

// WriteConnection stores a connection's login file (mode 600, directory 700).
func WriteConnection(dir, name, tool string, body []byte) error {
	p := filepath.Join(dir, ConnectionDir(name), ConnectionFile(tool))
	if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
		return err
	}
	return os.WriteFile(p, body, 0o600)
}

// LockConnection makes every file of a connection mode 600 and every folder 700 (az and gh write
// some files world-readable).
func LockConnection(dir, name string) error {
	return filepath.Walk(filepath.Join(dir, ConnectionDir(name)), func(p string, fi os.FileInfo, err error) error {
		if err != nil {
			return err
		}
		if fi.IsDir() {
			return os.Chmod(p, 0o700)
		}
		return os.Chmod(p, 0o600)
	})
}

// LoginEnv is the environment a tool's interactive login runs with, so the login lands in the
// town and not in the overseer's own config.
func LoginEnv(dir, name, tool string) []string {
	base := filepath.Join(dir, ConnectionDir(name))
	switch tool {
	case "az":
		return []string{"AZURE_CONFIG_DIR=" + filepath.Join(base, "azure")}
	case "gh":
		return []string{"GH_CONFIG_DIR=" + filepath.Join(base, "gh")}
	}
	return nil
}

// WithConnection returns a copy of c holding connection name on the first local runner, which then
// serves tools:<name>.
func (c *Config) WithConnection(name string, cn Connection) (*Config, error) {
	n := *c
	n.Connections = map[string]Connection{}
	for k, v := range c.Connections {
		n.Connections[k] = v
	}
	n.Connections[name] = cn
	m, err := n.tree()
	if err != nil {
		return nil, err
	}
	return c.from(m)
}

// ConnectionAccount is a short live check of a connection's login, for messages.
func ConnectionAccount(dir, name string, cn Connection) (string, error) {
	base := filepath.Join(dir, ConnectionDir(name))
	var cmd *exec.Cmd
	switch cn.Tool {
	case "kubectl":
		cmd = exec.Command("kubectl", "auth", "whoami", "-o", "jsonpath={.status.userInfo.username}", "--context", cn.Context)
		cmd.Env = append(os.Environ(), "KUBECONFIG="+filepath.Join(base, "kubeconfig"))
	case "az":
		cmd = exec.Command("az", "account", "show", "--query", "user.name", "-o", "tsv")
		cmd.Env = append(os.Environ(), LoginEnv(dir, name, "az")...)
	case "gh":
		cmd = exec.Command("gh", "api", "user", "--jq", ".login")
		cmd.Env = append(os.Environ(), LoginEnv(dir, name, "gh")...)
	case "gcx":
		cmd = exec.Command("gcx", "config", "current-context", "--context", cn.Context)
		cmd.Env = append(os.Environ(), "GCX_CONFIG="+filepath.Join(base, ConnectionFile("gcx")))
	default:
		return "", fmt.Errorf("unknown tool %s", cn.Tool)
	}
	out, err := cmd.CombinedOutput()
	return string(bytes.TrimSpace(out)), err
}

// ErrNoLogin is a connection not logged in yet: a runner starts without it and refuses its calls.
var ErrNoLogin = errors.New("not logged in")

// ConnectionFiles checks that a connection's login exists and that only the overseer can read it.
func ConnectionFiles(dir, name string, c Connection) error {
	login := filepath.Join(dir, ConnectionDir(name), ConnectionFile(c.Tool))
	if _, err := os.Stat(login); err != nil {
		return fmt.Errorf("%s is missing (%w)", filepath.Join(ConnectionDir(name), ConnectionFile(c.Tool)), ErrNoLogin)
	}
	open := ""
	filepath.Walk(login, func(path string, info os.FileInfo, err error) error {
		if err == nil && !info.IsDir() && info.Mode().Perm()&0o077 != 0 && open == "" {
			open = path
		}
		return nil
	})
	if open != "" {
		return fmt.Errorf("%s is readable by others (want mode 600)", open)
	}
	if b, _ := os.ReadFile(login); c.Tool == "gh" && !ghToken.Match(b) { // else gh takes the overseer's token from the OS keyring
		return fmt.Errorf("%s holds no token of its own (%w)", filepath.Join(ConnectionDir(name), ConnectionFile(c.Tool)), ErrNoLogin)
	}
	return nil
}

// ConnectionsReady is why a runner cannot start, or nil: each connection it holds (held) that is
// logged in has its own closed login (ConnectionFiles); one not logged in (ErrNoLogin) only waits.
func ConnectionsReady(dir string, held map[string]Connection) error {
	for _, id := range slices.Sorted(maps.Keys(held)) {
		if err := ConnectionFiles(dir, id, held[id]); err != nil && !errors.Is(err, ErrNoLogin) {
			return fmt.Errorf("connection %s: %v (pw connection add or pw connection login)", id, err)
		}
	}
	return nil
}

// ghToken is a gh login stored in its hosts.yml (gh auth login --insecure-storage).
var ghToken = regexp.MustCompile(`(?m)^\s+oauth_token:\s*\S`)
