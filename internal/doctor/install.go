package doctor

import (
	"context"
	"fmt"
	"net"
	"os/exec"
	"runtime"
	"strconv"
	"strings"
	"time"

	"github.com/asitha-w/pw-town/internal/runes"
	"github.com/asitha-w/pw-town/internal/town"
)

// Check is one install check of pw doctor: what, whether it passed, what was seen, the fix for
// this OS. A fix never needs sudo from pw; when one does (Linux packages) it is the overseer's.
type Check struct {
	Name, Detail, Fix string
	OK                bool
}

func try(name string, args ...string) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, name, args...).CombinedOutput()
	return strings.TrimSpace(string(out)), err
}

func dockerFix() string {
	if runtime.GOOS == "darwin" {
		return "install Docker Desktop or OrbStack (brew install --cask orbstack), then start it"
	}
	return "install Docker Engine: https://docs.docker.com/engine/install/ then: sudo usermod -aG docker $USER and log in again"
}

// Install runs the checks that need no town: OS, Docker, Compose, claude; with a town folder
// (dir not empty) also its ports, disk and Claude token.
func Install(dir string, c *town.Config) []Check {
	var out []Check
	add := func(name string, ok bool, detail, fix string) {
		out = append(out, Check{Name: name, OK: ok, Detail: detail, Fix: fix})
	}
	osOK := (runtime.GOOS == "darwin" || runtime.GOOS == "linux") && (runtime.GOARCH == "arm64" || runtime.GOARCH == "amd64")
	add("os", osOK, runtime.GOOS+"/"+runtime.GOARCH, "pw-town runs on macOS and Linux, arm64 or amd64")
	if _, err := exec.LookPath("docker"); err != nil {
		add("docker", false, "docker is not on PATH", dockerFix())
	} else if v, err := try("docker", "info", "--format", "{{.ServerVersion}}"); err != nil {
		fix := "start Docker Desktop or OrbStack"
		if runtime.GOOS == "linux" {
			fix = "sudo systemctl start docker (and add yourself to the docker group)"
		}
		add("docker", false, "the Docker daemon does not answer: "+firstLine(v), fix)
	} else {
		add("docker", true, "server "+v, "")
		v, err := try("docker", "compose", "version", "--short")
		major, _ := strconv.Atoi(strings.SplitN(strings.TrimPrefix(v, "v"), ".", 2)[0])
		add("compose", err == nil && major >= 2, "compose "+v,
			map[string]string{"darwin": "update Docker Desktop or OrbStack", "linux": "install the docker-compose-plugin package"}[runtime.GOOS])
	}
	if p, err := exec.LookPath("claude"); err != nil {
		add("claude code", false, "claude is not on PATH", "install Claude Code: npm install -g @anthropic-ai/claude-code")
	} else {
		add("claude code", true, p, "")
	}
	if c == nil {
		return out
	}
	tok, err := town.ReadSecret(dir, town.SecretClaude)
	add("claude token", err == nil && strings.TrimSpace(tok) != "", "the town's Claude token in .pw/secrets", "run in your terminal: ! pw secret claude")
	if !town.CoreHealth(c.Ports.Core, time.Second).Up {
		for _, p := range []int{c.Ports.Core, c.Ports.Postgres} {
			l, err := net.Listen("tcp", fmt.Sprintf("127.0.0.1:%d", p))
			if err == nil {
				l.Close()
			}
			add(fmt.Sprintf("port %d", p), err == nil, "free while the town is down", fmt.Sprintf("another program holds port %d (lsof -iTCP:%d); or pw config set ports...", p, p))
		}
	}
	free := town.FreeDisk(dir)
	add("disk", free == 0 || free >= 2<<30, fmt.Sprintf("%.1f GB free", float64(free)/(1<<30)), "free some disk")
	return out
}

func firstLine(s string) string {
	s, _, _ = strings.Cut(s, "\n")
	return runes.Cut(s, 200, "")
}

// DiskProblem is the Doctor's disk-low check (the same as the CLI's).
var DiskProblem = town.DiskProblem
