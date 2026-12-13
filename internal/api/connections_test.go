package api

import (
	"context"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/asitha-w/pw-town/internal/api/client"
	"github.com/asitha-w/pw-town/internal/runner"
	"github.com/asitha-w/pw-town/internal/town"
)

// The Doctor checks a connection with a fake kubectl: a passing check shows on the connection; a
// failing one raises connection-failing and is kept as a health report; a repair command that
// works is run once and the connection is reported repaired, with the problem gone.
func TestConnectionHealth(t *testing.T) {
	l := startLiveTown(t)
	ctx := context.Background()
	bin := filepath.Dir(l.count)
	down := filepath.Join(bin, "down")
	os.WriteFile(filepath.Join(bin, "kubectl"), []byte(`#!/bin/sh
if [ -f `+down+` ]; then echo "Unable to connect to the server: dial tcp 127.0.0.1:6443: connection refused" >&2; exit 1; fi
case "$1 $2" in
"auth whoami") printf 'ATTRIBUTE   VALUE\nUsername    kind-admin\n' ;;
"auth can-i") printf 'Resources  Non-Resource URLs  Resource Names  Verbs\n*.*  []  []  [*]\n' ;;
esac
`), 0o755)
	cfg, err := town.Load(l.dir)
	if err != nil {
		t.Fatal(err)
	}
	kube := func() client.Connection {
		t.Helper()
		var conns []client.Connection
		if _, err := l.session.Do(ctx, http.MethodGet, "/v1/connections", nil, &conns); err != nil {
			t.Fatal(err)
		}
		i := slices.IndexFunc(conns, func(c client.Connection) bool { return c.Name == "kube" })
		if i < 0 {
			t.Fatalf("no kube in %+v", conns)
		}
		return conns[i]
	}
	failing := func() bool {
		var issues []town.Problem
		if _, err := l.session.Do(ctx, http.MethodGet, "/v1/problems", nil, &issues); err != nil {
			t.Fatal(err)
		}
		return slices.ContainsFunc(issues, func(i town.Problem) bool {
			return i.ID == "connection-failing" && i.Subject == "connection:kube" && i.Severity == "broken"
		})
	}

	report := runner.Examine(ctx, l.dir, cfg, l.session, "asked", "kube")
	if k := kube(); report.Failing != 0 || k.Health == nil || !k.Health.OK || !strings.Contains(k.Health.Detail, "kind-admin") || failing() {
		t.Fatalf("a passing check: report %+v, kube %+v", report, k.Health)
	}

	os.WriteFile(down, nil, 0o644)
	report = runner.Examine(ctx, l.dir, cfg, l.session, "watch:pods", "kube")
	if k := kube(); report.State != "broken" || report.ID == "" || k.Health.OK || !strings.Contains(k.Health.Detail, "connection refused") || !failing() {
		t.Fatalf("a failing check: report %+v, kube %+v", report, k.Health)
	}

	conn := cfg.Connections["kube"]
	conn.Repair = "rm -f " + down
	cfg.Connections["kube"] = conn
	report = runner.Examine(ctx, l.dir, cfg, l.session, "watch:pods", "kube")
	if k := kube(); report.Repaired != 1 || report.Failing != 0 || !k.Health.OK || k.Health.Repair != "repaired" || failing() {
		t.Fatalf("a repaired connection: report %+v, kube %+v", report, k.Health)
	}

	var page client.HealthPage
	if _, err := l.session.Do(ctx, http.MethodGet, "/v1/health", nil, &page); err != nil {
		t.Fatal(err)
	}
	// the quiet first run on a watch's behalf would leave no report; "asked" is a full run and does.
	// The runner's own start round (this machine, every connection) may land too: its lines depend
	// on the machine the test runs on, so only this test's rounds and kube's line are read.
	own := slices.DeleteFunc(slices.Clone(page.Reports), func(r client.HealthReport) bool { return r.Cause == "start" })
	kubeOK := slices.ContainsFunc(page.Conns, func(h client.Health) bool { return h.Name == "kube" && h.OK && h.Repair == "repaired" })
	if len(own) != 3 || own[0].State != "healthy" || own[0].Repaired != 1 || !kubeOK {
		t.Fatalf("the health page: %+v", page)
	}
}

// A connection gets one agreement with an id; a command is recorded under it; a new label keeps the
// id; a changed target or agreement revokes it and makes the next id; a connection that is gone is
// revoked. (A worker's command under its run's connections: TestWorkLife.)
func TestConnectionAgreements(t *testing.T) {
	s, c := hallServer(t)
	ctx := context.Background()
	sync := func() []client.Connection {
		t.Helper()
		if err := SyncConnections(ctx, s.Pool, s.Town); err != nil {
			t.Fatal(err)
		}
		var cs []client.Connection
		if _, err := c.Do(ctx, http.MethodGet, "/v1/connections", nil, &cs); err != nil {
			t.Fatal(err)
		}
		return cs
	}
	cs := sync()
	if len(cs) != 1 || cs[0].ID != "connection-1" || cs[0].Name != "kube" || cs[0].Target != "kind-x" || !strings.HasPrefix(cs[0].Agreement, "Read only") ||
		cs[0].State != "active" || !slices.Contains(cs[0].Never, "kubectl delete") {
		t.Fatalf("first sync: %+v", cs)
	}
	sqlExec(t, s, `insert into town.record (kind, name, run, labels) values
		('call', 'session', 'session', '{"call": "call-1", "agreement": "connection-1", "refused": "no"}'),
		('call', 'session', 'session', '{"call": "call-2", "agreement": "connection-1", "refused": "yes"}')`)
	cn := s.Town.Connections["kube"]
	cn.Label = "Production cluster"
	s.Town.Connections["kube"] = cn
	if cs = sync(); len(cs) != 1 || cs[0].ID != "connection-1" || cs[0].Label != "Production cluster" || cs[0].Calls7d != 2 || cs[0].Refused7d != 1 || cs[0].LastCall == nil {
		t.Fatalf("after a label and two calls: %+v", cs)
	}
	cn.Context = "kind-y"
	s.Town.Connections["kube"] = cn
	if cs = sync(); len(cs) != 2 || cs[0].ID != "connection-2" || cs[0].Target != "kind-y" || cs[1].ID != "connection-1" || cs[1].State != "revoked" || cs[1].RevokedAt == nil {
		t.Fatalf("after a new target: %+v", cs)
	}
	var x client.IDRef
	if _, err := c.Do(ctx, http.MethodGet, "/v1/id/connection-2", nil, &x); err != nil || x.Kind != "connection" || x.Ref != "kube" {
		t.Errorf("id connection-2: %+v, err %v", x, err)
	}
	cn.Agreement, cn.Never = "Read, and restart a deployment when asked.", []string{"kubectl delete"}
	s.Town.Connections["kube"] = cn
	if cs = sync(); len(cs) != 3 || cs[0].ID != "connection-3" || cs[0].Agreement != cn.Agreement || len(cs[0].Never) != 1 {
		t.Fatalf("after a new agreement: %+v", cs)
	}
	s.Town.Connections = map[string]town.Connection{}
	if cs = sync(); len(cs) != 3 || cs[0].State != "revoked" || cs[1].State != "revoked" {
		t.Fatalf("after the login is gone: %+v", cs)
	}
}
