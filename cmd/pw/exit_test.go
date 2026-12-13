package main

import (
	"bytes"
	"fmt"
	"testing"

	"github.com/asitha-w/pw-town/internal/api/client"
)

func TestExitPrintsOneLineAndCode(t *testing.T) {
	var got int
	var buf bytes.Buffer
	oldExit, oldStderr := osExit, stderr
	osExit, stderr = func(c int) { got = c }, &buf
	defer func() { osExit, stderr = oldExit, oldStderr }()
	Exit(ExitRunning, "still running: pw x --result call-01")
	if got != 5 || buf.String() != "pw: still running: pw x --result call-01\n" {
		t.Fatalf("Exit: code %d, stderr %q", got, buf.String())
	}
}

func TestExitCode(t *testing.T) {
	cases := map[error]int{
		fmt.Errorf("plain"):                             ExitError,
		exitErr(ExitRefused, "no database"):             ExitRefused,
		fmt.Errorf("x: %w", &client.Error{Status: 403}): ExitStopped,
		&client.Error{Status: 401}:                      ExitError,
		&client.Error{Status: 409}:                      ExitError, // a stale write or an existing id
	}
	for err, want := range cases {
		if got := exitCode(err); got != want {
			t.Errorf("exitCode(%v) = %d, want %d", err, got, want)
		}
	}
}

func TestCoreRefusesWithoutDatabase(t *testing.T) {
	t.Setenv("PW_DATABASE_URL", "")
	root := newRoot()
	root.SetArgs([]string{"core"})
	if err := root.Execute(); exitCode(err) != ExitRefused {
		t.Fatalf("pw core without a database: %v (exit %d), want exit 2", err, exitCode(err))
	}
}

// pw runner --name must not read join's --dir default as a remote runner's folder.
func TestRunnerDirFlagsAreSeparate(t *testing.T) {
	cmd := newRunner()
	if got := cmd.Flags().Lookup("dir").Value.String(); got != "" {
		t.Fatalf("pw runner --dir defaults to %q, want empty", got)
	}
	join, _, err := cmd.Find([]string{"join"})
	if err != nil || join.Flags().Lookup("dir").Value.String() != "." {
		t.Fatalf("pw runner join --dir: %v", err)
	}
}
