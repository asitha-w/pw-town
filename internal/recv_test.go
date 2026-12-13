package internal

// dbos.Recv appears only where a core workflow waits for a person
// (flow/wait.go), where a runner step reads its own outcome (runner/step.go) and where the core
// waits for a runner to carry a call (flow/handoff.go).

import (
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

var recvAllowed = map[string]bool{
	"flow/wait.go":    true,
	"flow/handoff.go": true,
	"runner/step.go":  true,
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
			t.Errorf("%s calls dbos.Recv: only internal/flow/wait.go, internal/flow/handoff.go and internal/runner/step.go may", path)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

// TestWorkStartsOnlyInStartWork: the Work workflow starts in one place, Core.StartWork
// (flow/work.go), which writes its row first; flow/core.go registers it. Nothing enqueues it by its name.
func TestWorkStartsOnlyInStartWork(t *testing.T) {
	workFn := regexp.MustCompile(`\bc\.work,\s*(in\b|WorkIn\{|dbos\.)`) // the workflow function, run or registered
	err := filepath.WalkDir(".", func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return err
		}
		b, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		p := filepath.ToSlash(path)
		if workFn.Match(b) && p != "flow/work.go" && p != "flow/core.go" {
			t.Errorf("%s starts the Work workflow: only Core.StartWork may (flow/work.go)", path)
		}
		for _, l := range strings.Split(string(b), "\n") {
			if strings.Contains(l, "Enqueue") && strings.Contains(l, "WfWork") {
				t.Errorf("%s enqueues the Work workflow by name: only Core.StartWork starts it", path)
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}
