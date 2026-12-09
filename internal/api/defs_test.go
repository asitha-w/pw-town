package api

import (
	"context"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/asitha-w/pw-town/internal/api/client"
	"github.com/asitha-w/pw-town/internal/town"
)

const crashloops = `#!/usr/bin/env python3
# pw-watch: crashloops
# every: 1m
# respond: "Find why it crash loops."
print("")
`

// TestDefs: a second propose makes version 2, only your session activates a version, a replaced
// proposal cannot be activated, and the mirror holds the live body.
func TestDefs(t *testing.T) {
	t.Parallel()
	pool := dbPool(t)
	s, ts := testServer(t, pool, routes)
	s.Dir, s.Town = t.TempDir(), &town.Config{ID: "twn-test"}
	ctx := context.Background()
	m := client.New(ts.URL, callerTokens[Session])
	propose := func(body string) (Def, error) {
		var d Def
		_, err := m.Do(ctx, http.MethodPost, "/v1/defs", map[string]string{"body": body}, &d)
		return d, err
	}
	activate := func(v int) error {
		_, err := m.Do(ctx, http.MethodPost, "/v1/defs/watch/crashloops/activate", map[string]any{"version": v}, nil)
		return err
	}

	if _, err := propose("#!/bin/sh\n# pw-watch: x\n# every: 10s\n"); status(t, err) != http.StatusBadRequest {
		t.Fatalf("a watch past the guards: %v; want 400", err)
	}
	if _, err := client.New(ts.URL, callerTokens[Runner]).Do(ctx, http.MethodPost, "/v1/defs", map[string]string{"body": crashloops}, nil); status(t, err) != http.StatusForbidden {
		t.Fatalf("a runner proposing: %v; want 403", err)
	}
	d1, err := propose(crashloops)
	if err != nil || d1.Version != 1 || d1.State != "proposed" {
		t.Fatalf("propose: %+v %v", d1, err)
	}
	if again, _ := propose(crashloops); again.Version != 1 {
		t.Fatalf("the same body again made version %d", again.Version)
	}
	v2body := strings.Replace(crashloops, "every: 1m", "every: 2m", 1)
	d2, err := propose(v2body)
	if err != nil || d2.Version != 2 || d2.State != "proposed" {
		t.Fatalf("second propose: %+v %v", d2, err)
	}

	if _, err := client.New(ts.URL, callerTokens[Runner]).Do(ctx, http.MethodPost, "/v1/defs/watch/crashloops/activate", map[string]any{"version": 2}, nil); status(t, err) != http.StatusForbidden {
		t.Fatalf("a runner activating: %v; want 403", err)
	}
	if err := activate(1); status(t, err) != http.StatusConflict {
		t.Fatalf("activate the replaced proposal: %v; want 409", err)
	}
	if err := activate(2); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(filepath.Join(s.Dir, "watches", "crashloops.py")); string(b) != v2body {
		t.Fatalf("mirror %q", b)
	}

	if _, err := m.Do(ctx, http.MethodPost, "/v1/defs/watch/crashloops/pause", nil, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := m.Do(ctx, http.MethodPost, "/v1/defs/watch/crashloops/pause", nil, nil); status(t, err) != http.StatusConflict {
		t.Fatalf("pause twice: %v", err)
	}
	if _, err := m.Do(ctx, http.MethodPost, "/v1/defs/watch/crashloops/resume", nil, nil); err != nil {
		t.Fatal(err)
	}
	d3, _ := propose(strings.Replace(crashloops, "every: 1m", "every: 5m", 1))
	if err := activate(3); err != nil || d3.Version != 3 {
		t.Fatal(err)
	}
	var got struct {
		Versions []Def `json:"versions"`
	}
	if _, err := m.Do(ctx, http.MethodGet, "/v1/defs/watch/crashloops", nil, &got); err != nil {
		t.Fatal(err)
	}
	all := got.Versions
	if got := []string{all[0].State, all[1].State, all[2].State}; strings.Join(got, ",") != "active,retired,retired" {
		t.Fatalf("states %v", got)
	}
	var live []Def
	if _, err := m.Do(ctx, http.MethodGet, "/v1/defs", nil, &live); err != nil || len(live) != 1 || live[0].Version != 3 {
		t.Fatalf("list %+v %v", live, err)
	}
}
