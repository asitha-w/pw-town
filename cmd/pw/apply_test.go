package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/asitha-w/pw-town/internal/town"
)

// pw up after an upgrade restarts a local runner still on the old build, and says so; a runner on
// this build is left alone. The build is the one the runner writes when it starts.
func TestApplyRestartsAnOldRunner(t *testing.T) {
	version, commit = "1.2.0", "abc1234"
	t.Cleanup(func() { version, commit = "dev", "none" })
	dir := t.TempDir()
	os.MkdirAll(filepath.Join(dir, town.StateDir, "runners"), 0o755)
	os.WriteFile(buildStamp(dir, "local"), []byte(build()), 0o644)
	ran, _ := os.ReadFile(buildStamp(dir, "local"))
	if got := startWhy("local", false, true, string(ran)); got != "" {
		t.Errorf("a runner on this build: %q", got)
	}
	if got := startWhy("local", false, true, "1.1.0 0ld0000"); got != "restarted local runner local: it ran another build of pw than this one, 1.2.0 abc1234" {
		t.Errorf("a runner on the old build: %q", got)
	}
	if got := startWhy("local", false, true, ""); !strings.HasPrefix(got, "restarted local runner local") {
		t.Errorf("a runner from before the stamp: %q", got)
	}
	if got := startWhy("local", false, false, string(ran)); got != "started local runner local" {
		t.Errorf("a runner not running: %q", got)
	}
}

// Logging in again writes only the login: a connection already in town.yaml keeps every term byte
// for byte (so the agreement on record keeps its id), and only a new name gets the default entry.
func TestLoginKeepsTheTerms(t *testing.T) {
	dir := t.TempDir()
	c, _, err := town.Init(dir, town.InitOptions{Name: "t", NoDiscover: true})
	if err != nil {
		t.Fatal(err)
	}
	c.Connections = map[string]town.Connection{"gh": {Tool: "gh", Label: "our GitHub", Agreement: "only example/infra", Never: []string{"gh pr merge"},
		Changes: "propose", Namespaces: nil, Repair: "true", Runner: "local"},
		"kube": {Tool: "kubectl", Context: "kind-x", Namespaces: []string{"shop"}, Changes: "none"}}
	if err := c.Save(dir); err != nil {
		t.Fatal(err)
	}
	was, _ := os.ReadFile(filepath.Join(dir, "town.yaml"))
	bin := t.TempDir()
	os.WriteFile(filepath.Join(bin, "gh"), []byte("#!/bin/sh\nmkdir -p \"$GH_CONFIG_DIR\"\necho someone\n"), 0o755)
	t.Setenv("PATH", bin+":/bin:/usr/bin")
	t.Chdir(dir)
	var out bytes.Buffer
	root := newRoot()
	root.SetOut(&out)
	root.SetArgs([]string{"connection", "login", "gh"})
	if err := root.Execute(); err != nil || !strings.Contains(out.String(), "terms in town.yaml are as they were") {
		t.Fatalf("pw connection login gh: %v %s", err, out.String())
	}
	if b, _ := os.ReadFile(filepath.Join(dir, "town.yaml")); !bytes.Equal(b, was) {
		t.Fatalf("town.yaml changed:\n%s\nwas:\n%s", b, was)
	}
	if n, err := withConnection(c, "kube", town.Connection{Tool: "kubectl", Context: "kind-x"}); n != nil || err != nil {
		t.Errorf("pw connection add kube on its own context: %v %v", n, err)
	}
	if _, err := withConnection(c, "kube", town.Connection{Tool: "kubectl", Context: "kind-y"}); exitCode(err) != ExitRefused {
		t.Errorf("another context under the same name: %v", err)
	}
	if n, err := withConnection(c, "gcx", town.Connection{Tool: "gcx", Context: "ops"}); err != nil || n.Connections["gcx"].Tool != "gcx" || n.Connections["gh"].Agreement != "only example/infra" {
		t.Errorf("a new connection: %v %v", n, err)
	}
}
