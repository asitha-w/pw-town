package town

import (
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func TestInit(t *testing.T) {
	t.Setenv("PATH", t.TempDir()) // no kubectl, az or gh: an empty, valid town
	dir := t.TempDir()
	os.MkdirAll(filepath.Join(dir, ".claude"), 0o755)
	os.WriteFile(filepath.Join(dir, ".claude", "settings.json"), []byte(`{"model":"opus","permissions":{"allow":["Bash(ls)"]}}`), 0o644)
	os.MkdirAll(filepath.Join(dir, ".claude", "skills", "mine"), 0o755)
	os.WriteFile(filepath.Join(dir, ".claude", "skills", "mine", "SKILL.md"), []byte("mine"), 0o644)
	c, _, err := Init(dir, InitOptions{Name: "home"})
	if err != nil {
		t.Fatal(err)
	}
	if ps := c.Errors(); len(ps) > 0 || len(c.Connections) > 0 {
		t.Fatalf("init town: %v %v", ps, c.Connections)
	}
	if st, _ := os.Stat(filepath.Join(dir, PrivDir)); st.Mode().Perm() != 0o700 {
		t.Errorf(".pw mode %v", st.Mode().Perm())
	}
	var hashes map[string]string
	b, _ := os.ReadFile(filepath.Join(dir, SecretsDir, SecretTokensJSON))
	json.Unmarshal(b, &hashes)
	for _, role := range []string{"session", "runner"} {
		p := filepath.Join(dir, SecretsDir, TokenFile(role))
		if st, _ := os.Stat(p); st.Mode().Perm() != 0o600 {
			t.Errorf("%s mode %v", role, st.Mode().Perm())
		}
		tok, _ := ReadSecret(dir, TokenFile(role))
		if hashes[role] != HashToken(tok) || strings.Contains(string(b), tok) {
			t.Errorf("tokens.json for %s: hash mismatch or token in clear", role)
		}
	}
	// init leaves the overseer's own Claude Code settings as they are
	if s, _ := os.ReadFile(filepath.Join(dir, ".claude", "settings.json")); string(s) != `{"model":"opus","permissions":{"allow":["Bash(ls)"]}}` {
		t.Errorf("settings.json changed:\n%s", s)
	}
	// The /pw skill sits beside the overseer's own skills, user-invocable by its name.
	if b, _ := os.ReadFile(filepath.Join(dir, ".claude", "skills", "mine", "SKILL.md")); string(b) != "mine" {
		t.Errorf("init changed the overseer's skill: %q", b)
	}
	sk := filepath.Join(dir, ".claude", "skills", "pw", "SKILL.md")
	if b, _ := os.ReadFile(sk); !strings.HasPrefix(string(b), "---\nname: pw\n") {
		t.Errorf("the /pw skill: %q", b)
	}
	os.WriteFile(sk, []byte("edited"), 0o644) // kept by a later write that keeps; replaced by install
	if WriteSkill(filepath.Join(dir, ".claude"), true); readFile(sk) != "edited" {
		t.Errorf("keep replaced the skill")
	}
	if WriteSkill(filepath.Join(dir, ".claude"), false); readFile(sk) == "edited" {
		t.Errorf("install kept a stale skill")
	}
	if _, _, err := Init(dir, InitOptions{}); err == nil || !strings.Contains(err.Error(), "pw config") {
		t.Fatalf("second init: %v", err)
	}
}

func readFile(p string) string { b, _ := os.ReadFile(p); return string(b) }

func TestDiscover(t *testing.T) {
	bin := t.TempDir()
	for name, script := range map[string]string{
		"kubectl": "echo prod-cluster; echo kind-sample",
		"az":      "echo 'Prod Sub'",
		"gh":      "echo octo",
	} {
		os.WriteFile(filepath.Join(bin, name), []byte("#!/bin/sh\n"+script+"\n"), 0o755)
	}
	t.Setenv("PATH", bin+":/bin:/usr/bin")
	dir := t.TempDir()
	c, d, err := Init(dir, InitOptions{Name: "home"})
	if err != nil {
		t.Fatal(err)
	}
	if len(d.Proposals()) != 4 || len(c.Connections) != 0 {
		t.Fatalf("proposals %+v", d.Proposals())
	}
	y, _ := os.ReadFile(filepath.Join(dir, File))
	for _, want := range []string{"#   kube-prod-cluster: {tool: kubectl, context: prod-cluster}", "#   gh: {tool: gh", "#   az: {tool: az"} {
		if !strings.Contains(string(y), want) {
			t.Errorf("town.yaml lacks %q", want)
		}
	}
}

func TestConnectionKube(t *testing.T) {
	bin := t.TempDir()
	os.WriteFile(filepath.Join(bin, "kubectl"), []byte("#!/bin/sh\nprintf 'apiVersion: v1\\nusers:\\n- user:\\n    exec:\\n      command: kubelogin\\n'\n"), 0o755)
	t.Setenv("PATH", bin)
	dir := t.TempDir()
	c, _, err := Init(dir, InitOptions{Name: "home", NoDiscover: true})
	if err != nil {
		t.Fatal(err)
	}
	body, plugin, err := KubeconfigFor("prod")
	if err != nil || plugin != "kubelogin" {
		t.Fatalf("kubeconfig: %v %q", err, plugin)
	}
	n, err := c.WithConnection("kube-prod", Connection{Tool: "kubectl", Context: "prod"})
	if err != nil {
		t.Fatal(err)
	}
	if n.Connections["kube-prod"].Context != "prod" {
		t.Fatalf("keys %+v", n.Connections)
	}
	if err := WriteConnection(dir, "kube-prod", "kubectl", body); err != nil {
		t.Fatal(err)
	}
	st, _ := os.Stat(filepath.Join(dir, ConnectionDir("kube-prod"), "kubeconfig"))
	if st.Mode().Perm() != 0o600 {
		t.Fatal(st.Mode())
	}
}

func TestUnitPathSuffix(t *testing.T) {
	want := map[string]string{"linux": ".service", "darwin": ".plist"}[runtime.GOOS]
	if p := (&Config{ID: "twn-abc"}).UnitPath("local"); want != "" && !strings.HasSuffix(p, want) {
		t.Errorf("unit path %s does not end in %s", p, want)
	}
}
