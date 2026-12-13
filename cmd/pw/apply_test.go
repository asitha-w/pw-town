package main

import (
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
