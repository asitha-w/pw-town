package runner

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/asitha-w/pw-town/internal/flow"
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

// A local runner never serves agents: an agent that thinks never runs where the logins are. Only a
// local runner serves calls.
func TestChecksLocalAgents(t *testing.T) {
	dir, c := setup(t)
	c.Runners[1].Serves = append(c.Runners[1].Serves, "agents")
	_, _, err := Check(dir, c, "local", 0)
	wantRefused(t, err, "agents think in a container")
	dir, c = setup(t)
	c.Runners[0].Serves = append(c.Runners[0].Serves, "calls")
	InContainer = func() bool { return true }
	_, _, err = Check(dir, c, "workers", 0)
	wantRefused(t, err, "a local or remote runner serves calls")
}

func TestChecksConnectionFiles(t *testing.T) {
	dir, c := setup(t)
	os.Chmod(filepath.Join(dir, town.ConnectionDir("kube"), "kubeconfig"), 0o644)
	_, _, err := Check(dir, c, "local", 0)
	wantRefused(t, err, "want mode 600")
}

// One connection not logged in keeps no runner down: the local runner starts, a call through that
// connection is refused with the fix and never runs its tool, its tool's environment points at no
// login (never the overseer's own), and the logged-in connection's calls run.
func TestNotLoggedInConnection(t *testing.T) {
	dir, c := setup(t)
	c.Connections["gh"] = town.Connection{Tool: "gh"}
	if _, _, err := Check(dir, c, "local", 0); err != nil {
		t.Fatalf("a runner with gh not logged in: %v", err)
	}
	ran := filepath.Join(t.TempDir(), "ran")
	bin := os.Getenv("PATH")
	for _, tool := range []string{"gh", "kubectl"} {
		os.WriteFile(filepath.Join(bin, tool), []byte("#!/bin/sh\necho "+tool+" >> "+ran+"\n"), 0o755)
	}
	t.Setenv("PATH", bin+":/bin:/usr/bin")
	carrier := &Carrier{Dir: dir, Held: c.Held("local")}
	out := carrier.run(context.Background(), flow.Handoff{CommandIn: flow.CommandIn{ID: "c1", Connection: "gh", Argv: []string{"gh", "api", "user"}, TimeoutS: 5}, Tool: "gh"})
	if out.State != "refused" || !strings.Contains(out.Rule, "gh/hosts.yml is missing") || !strings.Contains(out.Rule, "pw connection login gh") {
		t.Fatalf("a call through gh: %+v", out)
	}
	if out = carrier.run(context.Background(), flow.Handoff{CommandIn: flow.CommandIn{ID: "c2", Connection: "kube", Argv: []string{"kubectl", "get", "nodes"}, TimeoutS: 5}, Tool: "kubectl"}); out.State != "done" {
		t.Fatalf("a call through kube: %+v", out)
	}
	if b, _ := os.ReadFile(ran); string(b) != "kubectl\n" {
		t.Fatalf("tools run: %q", b)
	}
	os.MkdirAll(filepath.Join(dir, town.ConnectionDir("gh"), "gh"), 0o700) // a hosts.yml with a user and no token sends gh to the keyring
	os.WriteFile(filepath.Join(dir, town.ConnectionDir("gh"), "gh", "hosts.yml"), []byte("github.com:\n    user: someone\n"), 0o600)
	for _, e := range ShellEnv(dir, c.Held("local")) {
		if strings.HasPrefix(e, "GH_CONFIG_DIR=") && e != "GH_CONFIG_DIR="+filepath.Join(os.DevNull, "no-login", "gh") {
			t.Fatalf("gh without a token of its own: %s", e)
		}
	}
	if err := town.ConnectionsReady(dir, c.Held("local")); err != nil {
		t.Fatalf("gh with no token of its own is not logged in: %v", err)
	}
}
