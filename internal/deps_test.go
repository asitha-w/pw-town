package internal

// The dependency rules between the packages, checked with `go list`.

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

const mod = "github.com/asitha-w/pw-town"

type rule struct {
	pkg       string // the package whose dependencies are checked
	forbidden string // an import path prefix it must not reach
	direct    bool   // check only the package's own imports, not everything it reaches
	why       string
}

var rules = []rule{
	{"internal/runner", mod + "/internal/store", false, "only api, flow and know import store"},
	{"internal/guard", mod + "/internal/store", false, "only api, flow and know import store"},
	{"internal/doctor", mod + "/internal/store", false, "only api, flow and know import store"},
	{"internal/town", mod + "/internal/store", false, "only api, flow and know import store"},
	{"internal/watch", mod + "/internal/store", false, "only api, flow and know import store"},
	{"internal/plan", mod + "/internal/store", false, "only api, flow and know import store"},
	{"internal/view", mod + "/internal/store", false, "only api, flow and know import store"},
	{"internal/doctor", "github.com/dbos-inc/", false, "the doctor never imports DBOS (the repairer is independent of what it repairs)"},
	// The client is what the CLI, runners and doctor hold: it reaches neither the database nor
	// DBOS nor the server side of the API.
	{"internal/api/client", mod + "/internal/store", false, "the client talks HTTP only"},
	{"internal/api/client", "github.com/dbos-inc/", false, "the client talks HTTP only"},
	{"internal/api/client", mod + "/internal/api", false, "the client never imports the server side of the API"},
	// pw is one binary and `pw core` links the server, so the CLI is checked on its own imports.
	{"cmd/pw", mod + "/internal/store", true, "only api, flow and know import store; the CLI talks to the core's API"},
}

func TestDependencyRules(t *testing.T) {
	for _, r := range rules {
		args := []string{"list", "-deps", "../" + r.pkg}
		if r.direct {
			args = []string{"list", "-f", `{{join .Imports "\n"}}`, "../" + r.pkg}
		}
		out, err := exec.Command("go", args...).CombinedOutput()
		if err != nil {
			t.Fatalf("go %s: %v\n%s", strings.Join(args, " "), err, out)
		}
		for _, dep := range strings.Fields(string(out)) {
			if dep == r.forbidden || strings.HasPrefix(dep, r.forbidden) && !strings.HasPrefix(dep, r.forbidden+"/client") {
				t.Errorf("dependency rule broken: %s imports %s (%s)", r.pkg, dep, r.why)
			}
		}
	}
}

// Only cmd/pw/core.go starts the server; every other command goes through the client.
func TestOnlyCoreCommandImportsServer(t *testing.T) {
	files, err := filepath.Glob("../cmd/pw/*.go")
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range files {
		if strings.HasSuffix(f, "_test.go") || filepath.Base(f) == "core.go" {
			continue
		}
		b, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(string(b), `"`+mod+`/internal/api"`) {
			t.Errorf("%s imports internal/api: only cmd/pw/core.go may; commands use internal/api/client", f)
		}
	}
}
