package api

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/asitha-w/pw-town/internal/api/client"
	"github.com/asitha-w/pw-town/internal/flow"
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

// TestKillSwitch: pw stop sets the setting stopped (one row, set in place, no id); while it is set
// a watch's tick runs nothing and no agent work may start; pw start deletes it and the tick runs.
func TestKillSwitch(t *testing.T) {
	l := startLiveTown(t)
	ctx := context.Background()
	addWatch(t, l, "ok", 1, "active", "#!/bin/sh\n# pw-watch: ok\n# every: 1m\necho\n")
	setting := func() (n int, doc string) {
		l.srv.Pool.QueryRow(ctx, `select count(*), coalesce(max(doc::text), '') from town.defs where kind = 'setting' and name = 'stopped'
			and version = 1`).Scan(&n, &doc)
		return
	}
	for _, all := range []bool{false, true} {
		if err := post(ctx, l.session, "/v1/stop", map[string]bool{"all": all}, nil); err != nil {
			t.Fatal(err)
		}
	}
	var ids int
	l.srv.Pool.QueryRow(ctx, `select count(*) from town.enums where set = 'id' and ref = 'stopped'`).Scan(&ids)
	if n, doc := setting(); n != 1 || doc != `{"all": true}` || ids != 0 {
		t.Fatalf("stopped: %d rows, %s, %d ids", n, doc, ids)
	}
	if run := tick(t, l, flow.WatchTickIn{Name: "ok", Kind: "tick"}); run != "" {
		t.Fatalf("a tick ran while stopped: %s", run)
	}
	var halted bool
	if err := l.srv.Pool.QueryRow(ctx, `select `+flow.Stopped).Scan(&halted); !halted || err != nil {
		t.Fatalf("halt while stopped: %v %v", halted, err)
	}
	if err := post(ctx, l.session, "/v1/start", nil, nil); err != nil {
		t.Fatal(err)
	}
	if n, _ := setting(); n != 0 {
		t.Fatal("started, the setting stays")
	}
	if run := tick(t, l, flow.WatchTickIn{Name: "ok", Kind: "tick"}); run == "" {
		t.Fatal("started, the tick ran nothing")
	}
}

// TestRunnerHeartbeat: a runner is a def of kind runner named by its executor id. Its beat moves
// live, never makes a version and sends no change notice; a change of what it declares does.
func TestRunnerHeartbeat(t *testing.T) {
	t.Parallel()
	s, _ := hallServer(t)
	ctx := context.Background()
	conn, err := s.Pool.Acquire(ctx)
	if err != nil {
		t.Fatal(err)
	}
	listener := conn.Hijack()
	defer listener.Close(ctx)
	if _, err := listener.Exec(ctx, "listen town_changed"); err != nil {
		t.Fatal(err)
	}
	notice := func() bool {
		wctx, cancel := context.WithTimeout(ctx, 500*time.Millisecond)
		defer cancel()
		_, err := listener.WaitForNotification(wctx)
		return err == nil
	}
	started := time.Now()
	beat := func(serves ...string) (seen string, versions int) {
		b, _ := json.Marshal(client.Heartbeat{ID: "runner-w1", Name: "workers", Where: "docker", Serves: serves, Version: "test", StartedAt: started})
		w := httptest.NewRecorder()
		s.heartbeat(w, httptest.NewRequest(http.MethodPost, "/v1/runners/heartbeat", bytes.NewReader(b)))
		if w.Code != http.StatusOK {
			t.Fatalf("heartbeat: %d %s", w.Code, w.Body)
		}
		s.Pool.QueryRow(ctx, `select max(live->>'seen'), count(*) from town.defs where kind = 'runner' and name = 'runner-w1'`).Scan(&seen, &versions)
		return
	}
	first, _ := beat("agents")
	if !notice() {
		t.Fatal("no notice for a new runner")
	}
	if seen, versions := beat("agents"); seen == first || versions != 1 || notice() {
		t.Fatalf("a second beat: seen %s (was %s), %d versions, or a notice", seen, first, versions)
	}
	if rs, err := liveRunners(ctx, s); err != nil || len(rs) != 1 || rs[0].Name != "workers" || rs[0].Serves[0] != "agents" {
		t.Fatalf("live runners: %+v %v", rs, err)
	}
	if _, versions := beat("agents", "watches"); versions != 1 || !notice() {
		t.Fatalf("a new declaration: %d versions, or no notice", versions)
	}
	// the shared runner token beats only as a local or docker runner of town.yaml, as one of its executors
	for _, hb := range []client.Heartbeat{{ID: "runner-x", Name: "workers"}, {ID: "runner-w1", Name: "elsewhere"}, {ID: "far", Name: "far", Where: "remote"}} {
		b, _ := json.Marshal(hb)
		w := httptest.NewRecorder()
		s.heartbeat(w, httptest.NewRequest(http.MethodPost, "/v1/runners/heartbeat", bytes.NewReader(b)))
		if w.Code != http.StatusForbidden {
			t.Errorf("a beat as %+v: %d", hb, w.Code)
		}
	}
}
