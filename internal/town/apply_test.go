package town

import (
	"flag"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

var update = flag.Bool("update", false, "rewrite golden files")

func TestCompose(t *testing.T) {
	c, _ := Parse(mustRead("testdata/valid.yaml"))
	b, err := c.Compose("pw-town:dev")
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(b), "docker.sock") {
		t.Fatal("a Docker socket is mounted")
	}
	var f struct {
		Name     string
		Services map[string]composeService
	}
	if err := yaml.Unmarshal(b, &f); err != nil {
		t.Fatal(err)
	}
	if f.Name != "pw-4k2m9q" || len(f.Services) != 4 { // postgres, core, 2 workers
		t.Fatalf("project %s, %d services", f.Name, len(f.Services))
	}
	for name, s := range f.Services {
		for _, p := range s.Ports {
			if !strings.HasPrefix(p, "127.0.0.1:") {
				t.Errorf("%s publishes %s beyond 127.0.0.1", name, p)
			}
		}
		if s.Restart != "unless-stopped" {
			t.Errorf("%s restart %s", name, s.Restart)
		}
		vols := strings.Join(s.Volumes, " ")
		if strings.Contains(vols, "overseer.key") || strings.Contains(vols, "./secrets:") {
			t.Errorf("%s mounts the approval key: %s", name, vols)
		}
		if name != "core" && (strings.Contains(vols, "sign.key") || strings.Contains(vols, "tokens.json") || strings.Contains(vols, "pw_core")) {
			t.Errorf("%s gets the core's secrets: %s", name, vols)
		}
		if strings.HasPrefix(name, "runner-") && !strings.Contains(vols, "tokens/runner") {
			t.Errorf("%s lacks its token", name)
		}
		// the agents' ring: no connection's login, no session token, no .pw/state, its workers' work folders
		if strings.HasPrefix(name, "runner-") && (strings.Contains(vols, "connection") || strings.Contains(vols, "session") ||
			strings.Contains(vols, "./state:") || !strings.Contains(vols, "./work:/town-rw/work")) {
			t.Errorf("%s mounts a login or lacks the work folders: %s", name, vols)
		}
		for _, v := range s.Volumes {
			if strings.Contains(v, "/secrets/") && !strings.HasSuffix(v, ":ro") {
				t.Errorf("%s mounts a secret writable: %s", name, v)
			}
		}
	}
	if f.Services["runner-workers-1"].Environment["PW_RUNNER_INDEX"] != "1" {
		t.Error("runner index")
	}
}

func TestUnits(t *testing.T) {
	c, _ := Parse(mustRead("testdata/valid.yaml"))
	for goos, file := range map[string]string{"darwin": "testdata/runner.plist", "linux": "testdata/runner.service"} {
		got := c.Unit(goos, "/home/me/town", "/usr/local/bin/pw", "local")
		if *update {
			os.WriteFile(file, []byte(got), 0o644)
		}
		if want, _ := os.ReadFile(file); got != string(want) {
			t.Errorf("%s unit differs from %s:\n%s", goos, file, got)
		}
	}
}

func TestExecutorIDs(t *testing.T) {
	c, _ := Parse(mustRead("testdata/valid.yaml"))
	if c.EnsureExecutorIDs() {
		t.Fatal("complete ids changed")
	}
	c.Runners[0].Count = 3
	if !c.EnsureExecutorIDs() || len(c.Runners[0].ExecutorIDs) != 3 || c.Runners[0].ExecutorIDs[0] != "runner-a1b2c3" {
		t.Fatal(c.Runners[0].ExecutorIDs)
	}
}

func TestCheckLocal(t *testing.T) {
	dir := t.TempDir()
	c, _, err := Init(dir, InitOptions{Name: "home", NoDiscover: true})
	if err != nil {
		t.Fatal(err)
	}
	has := func(is []Problem, id string) bool {
		for _, i := range is {
			if i.ID == id {
				return true
			}
		}
		return false
	}
	is := CheckLocal(dir, c, Health{Error: "connection refused"})
	for _, id := range []string{"core-down", "config-drift", "local-runner-dead"} {
		if !has(is, id) {
			t.Errorf("missing %s in %v", id, is)
		}
	}
	if has(CheckLocal(dir, c, Health{Up: true, DB: "unreachable"}), "postgres-down") == false {
		t.Error("postgres-down")
	}
	b, _ := c.Marshal()
	os.WriteFile(filepath.Join(dir, Applied), b, 0o644)
	if has(CheckLocal(dir, c, Health{Up: true, DB: "ok"}), "config-drift") {
		t.Error("drift after apply")
	}
	n, _ := c.WithConnection("gh", Connection{Tool: "gh"})
	n.Runners[0].Where = "moon"
	if is := CheckLocal(dir, n, Health{Up: true, DB: "ok"}); !has(is, "config-invalid") {
		t.Error("config-invalid")
	}
}
