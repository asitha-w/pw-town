package internal

// dbos.Recv appears only where a core workflow waits for a person
// (flow/wait.go) and where a runner step reads its own outcome (runner/step.go).

import (
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

var recvAllowed = map[string]bool{
	"flow/wait.go":   true,
	"runner/step.go": true,
}

func TestRecvOnlyInAllowedFiles(t *testing.T) {
	err := filepath.WalkDir(".", func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return err
		}
		b, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		if strings.Contains(string(b), "dbos.Recv") && !recvAllowed[filepath.ToSlash(path)] {
			t.Errorf("%s calls dbos.Recv: only internal/flow/wait.go and internal/runner/step.go may", path)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

// TestWorkStartsOnlyInIntake: the work workflow starts in one place, intake's startWork
// (flow/intake.go); flow/core.go registers it. Nothing enqueues it by its name.
func TestWorkStartsOnlyInIntake(t *testing.T) {
	workFn := regexp.MustCompile(`\.investigation,\s*(InvestigationIn\{|dbos\.)`) // the workflow function, run or registered
	err := filepath.WalkDir(".", func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return err
		}
		b, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		p := filepath.ToSlash(path)
		if workFn.Match(b) && p != "flow/intake.go" && p != "flow/core.go" {
			t.Errorf("%s starts the work workflow: only intake may (flow/intake.go, startWork)", path)
		}
		for _, l := range strings.Split(string(b), "\n") {
			if strings.Contains(l, "Enqueue") && strings.Contains(l, "WfWork") {
				t.Errorf("%s enqueues the work workflow by name: only intake starts it", path)
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}
