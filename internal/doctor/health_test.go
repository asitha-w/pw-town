package doctor

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/asitha-w/pw-town/internal/api/client"
	"github.com/asitha-w/pw-town/internal/town"
)

// townWith is a town folder holding one kubectl connection with its login file in place.
func townWith(t *testing.T, conn town.Connection) (string, *town.Config) {
	t.Helper()
	dir := t.TempDir()
	if err := town.WriteConnection(dir, "kube", "kubectl", []byte("apiVersion: v1\n")); err != nil {
		t.Fatal(err)
	}
	cfg := town.Defaults()
	cfg.Connections = map[string]town.Connection{"kube": conn}
	return dir, &cfg
}

// A connection that reaches its system is ok, with who it logs in as and what its login may
// change; one that does not is broken, and its fix is the tool's login.
func TestConnectionCheck(t *testing.T) {
	dir, cfg := townWith(t, town.Connection{Tool: "kubectl", Context: "dev"})
	up := true
	run := func(_ context.Context, _ string, argv []string) (string, string, int) {
		switch {
		case !up:
			return "", "Unable to connect to the server: connection refused\nmore", 1
		case argv[2] == "whoami":
			return "ATTRIBUTE   VALUE\nUsername    reader\n", "", 0
		}
		return "Resources  Non-Resource URLs  Resource Names  Verbs\npods  []  []  [get list]\nselfsubjectaccessreviews.authorization.k8s.io  []  []  [create]\nsecrets  []  []  [delete]\n", "", 0
	}
	lines := Connections(context.Background(), dir, cfg, nil, true, run)
	if len(lines) != 1 || !lines[0].OK || !strings.HasPrefix(lines[0].Detail, "as reader; its login CAN WRITE (1 rules: secrets [delete])") {
		t.Fatalf("a reachable connection: %+v", lines)
	}
	up = false
	lines = Connections(context.Background(), dir, cfg, []string{"kube"}, false, run)
	if lines[0].OK || lines[0].Severity != "broken" || lines[0].Detail != "Unable to connect to the server: connection refused" ||
		lines[0].Fix != "! pw connection login kube" || lines[0].Repair != "" {
		t.Fatalf("an unreachable connection: %+v", lines[0])
	}
	if got := Connections(context.Background(), dir, cfg, []string{"other"}, false, run); len(got) != 0 {
		t.Fatalf("a name the town does not have: %+v", got)
	}
}

// A repair command is run once when the check fails: when it helps the line says repaired, when
// it does not (or fails itself) the line stays broken and says why.
func TestConnectionRepair(t *testing.T) {
	marker := filepath.Join(t.TempDir(), "up")
	run := func(context.Context, string, []string) (string, string, int) {
		if _, err := os.Stat(marker); err != nil {
			return "", "dial tcp 127.0.0.1:3000: connection refused", 1
		}
		return "Username  reader\n", "", 0
	}
	for repair, want := range map[string]string{
		"touch " + marker:     "repaired",
		"true":                "failed: the check still fails after the repair",
		"echo no >&2; exit 3": "failed: exit status 3: no",
	} {
		os.Remove(marker)
		dir, cfg := townWith(t, town.Connection{Tool: "kubectl", Repair: repair})
		line := Connections(context.Background(), dir, cfg, nil, false, run)[0]
		if line.Repair != want || line.OK != (want == "repaired") {
			t.Errorf("repair %q: %+v", repair, line)
		}
		if !line.OK && line.Fix != repair {
			t.Errorf("repair %q: the fix is %q, want the repair command", repair, line.Fix)
		}
	}
}

// A login file that is missing or readable by others fails before any command runs.
func TestConnectionFiles(t *testing.T) {
	dir, cfg := townWith(t, town.Connection{Tool: "kubectl"})
	ran := false
	run := func(context.Context, string, []string) (string, string, int) { ran = true; return "", "", 0 }
	login := filepath.Join(dir, town.ConnectionDir("kube"), town.ConnectionFile("kubectl"))
	os.Chmod(login, 0o644)
	if line := Connections(context.Background(), dir, cfg, nil, false, run)[0]; line.OK || !strings.Contains(line.Detail, "readable by others") || ran {
		t.Fatalf("an open login file: %+v, ran %v", line, ran)
	}
	os.Remove(login)
	if line := Connections(context.Background(), dir, cfg, nil, false, run)[0]; line.OK || !strings.Contains(line.Detail, "is missing") || ran {
		t.Fatalf("a missing login file: %+v, ran %v", line, ran)
	}
}

// The town section has one ok line per check, or one line per problem of a failing check; a
// report counts them and takes the worst state.
func TestTownAndReport(t *testing.T) {
	_, cfg := townWith(t, town.Connection{Tool: "kubectl"})
	problems := []town.Problem{
		town.NewProblem("watch-failing", "watch:pods", "Watch pods is failing", "3 failures in a row", ""),
		town.NewProblem("watch-failing", "watch:lag", "Watch lag is failing", "4 failures in a row", ""),
	}
	byName := map[string]client.Health{}
	var lines []client.Health
	for _, line := range Town("", cfg, problems) {
		if line.Name == "watches: pods" || line.Name == "watches: lag" || line.Name == "watches" || line.Name == "runners" {
			byName[line.Name] = line
			lines = append(lines, line)
		}
	}
	if _, whole := byName["watches"]; whole || byName["watches: pods"].Severity != "degraded" || byName["watches: lag"].Fix != "pw show <watch>" || !byName["runners"].OK {
		t.Fatalf("the town section: %+v", byName)
	}
	lines = append(lines, client.Health{Section: "connection", Name: "kube", OK: true, Repair: "repaired"})
	if r := Report("hourly", lines); r.State != "degraded" || r.Checks != 4 || r.Failing != 2 || r.Repaired != 1 {
		t.Fatalf("the report: %+v", r)
	}
	lines = append(lines, client.Health{Section: "connection", Name: "gh", Severity: "broken"})
	if r := Report("hourly", lines); r.State != "broken" || r.Failing != 3 {
		t.Fatalf("a broken check: %+v", r)
	}
	if lines := Town("", nil, nil); len(lines) == 0 || lines[len(lines)-1].Name == "disk" {
		t.Fatalf("outside a town: the install checks alone, got %+v", lines)
	}
}

// Every problem of the catalogue fails a line of the town section, except a failing connection,
// which is its own section's line: a problem no group names is shown by pw now and missed by the
// Doctor (a knowledge file that does not validate was).
func TestEveryProblemHasADoctorLine(t *testing.T) {
	for id := range town.Catalogue {
		if id == "connection-failing" {
			continue
		}
		if !slices.ContainsFunc(townChecks, func(g struct {
			name string
			ids  []string
		}) bool {
			return slices.Contains(g.ids, id)
		}) {
			t.Errorf("problem %s fails no line of the Doctor's town section", id)
		}
	}
}
