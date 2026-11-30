package internal

// dbos.Recv appears only where a core workflow waits for a person
// (flow/wait.go) and where a runner step reads its own outcome (runner/step.go).

import (
	"io/fs"
	"os"
	"path/filepath"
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
