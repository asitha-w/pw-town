package main

import (
	"bytes"
	"strings"
	"testing"
)

func TestVersionPrintsCommit(t *testing.T) {
	commit = "abc1234"
	root := newRoot()
	var out bytes.Buffer
	root.SetOut(&out)
	root.SetArgs([]string{"version"})
	if err := root.Execute(); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "commit abc1234") {
		t.Fatalf("version output %q does not name the commit", out.String())
	}
}
