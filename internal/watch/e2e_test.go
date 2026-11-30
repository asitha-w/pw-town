package watch

import (
	"os"
	"path/filepath"
	"testing"
)

// TestE2EWatches: the end-to-end tests' watches pass the guards.
func TestE2EWatches(t *testing.T) {
	fs, _ := filepath.Glob("../../test/e2e/watches/*")
	if len(fs) == 0 {
		t.Fatal("no watches in test/e2e/watches")
	}
	for _, f := range fs {
		b, _ := os.ReadFile(f)
		if _, err := Parse(string(b)); err != nil {
			t.Errorf("%s: %v", f, err)
		}
	}
}
