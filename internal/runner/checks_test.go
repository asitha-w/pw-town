package runner

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/asitha-w/pw-town/internal/town"
)

func setup(t *testing.T) (string, *town.Config) {
	t.Helper()
	t.Setenv("PATH", t.TempDir())
	dir := t.TempDir()
	c, _, err := town.Init(dir, town.InitOptions{Name: "t", NoDiscover: true})
	if err != nil {
		t.Fatal(err)
	}
	c.Connections = map[string]town.Connection{"kube": {Tool: "kubectl"}}
	c.Runners[0].ExecutorIDs, c.Runners[1].ExecutorIDs = []string{"runner-w"}, []string{"runner-l"}
	os.MkdirAll(filepath.Join(dir, town.ConnectionDir("kube")), 0o700)
	os.WriteFile(filepath.Join(dir, town.ConnectionDir("kube"), "kubeconfig"), []byte("x"), 0o600)
	InContainer = func() bool { return false }
	return dir, c
}

func wantRefused(t *testing.T, err error, msg string) {
	t.Helper()
	var re *ErrRefused
	if !errors.As(err, &re) || !strings.Contains(err.Error(), msg) {
		t.Fatalf("got %v; want a refusal with %q", err, msg)
	}
}

func TestChecks(t *testing.T) {
	dir, c := setup(t)
	if _, id, err := Check(dir, c, "local", 0); err != nil || id != "runner-l" {
		t.Fatalf("local: %v %s", err, id)
	}
	InContainer = func() bool { return true }
	if _, _, err := Check(dir, c, "workers", 0); err != nil {
		t.Fatalf("workers: %v", err)
	}
	InContainer = func() bool { return false }
	_, _, err := Check(dir, c, "workers", 0)
	wantRefused(t, err, "where: docker in town.yaml but runs on the host")
}

// A local runner may serve agents: workers run on the overseer's machine with their shell.
func TestChecksLocalAgents(t *testing.T) {
	dir, c := setup(t)
	c.Runners[1].Serves = append(c.Runners[1].Serves, "agents")
	if _, _, err := Check(dir, c, "local", 0); err != nil {
		t.Fatal(err)
	}
}

func TestChecksConnectionFiles(t *testing.T) {
	dir, c := setup(t)
	os.Chmod(filepath.Join(dir, town.ConnectionDir("kube"), "kubeconfig"), 0o644)
	_, _, err := Check(dir, c, "local", 0)
	wantRefused(t, err, "want mode 600")
}
