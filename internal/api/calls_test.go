package api

import (
	"context"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/asitha-w/pw-town/internal/api/client"
	"github.com/asitha-w/pw-town/internal/runner"
	"github.com/asitha-w/pw-town/internal/town"
)

// liveTown is a running core (in process, over httptest) and a local runner holding connections
// kube and gh, serving watches and calls, with a fake kubectl that counts its runs.
type liveTown struct {
	dir, count string
	srv        *Server
	session    *client.Client
	dbURL      string
	stop       func() // stops the core (the runners keep running)
	url        string
	cfg        CoreConfig
	handler    *atomic.Pointer[http.Handler] // what the test server serves: the core of the moment
}

// restart stops the core and starts a new one on the same folder, database and URL, as a core that
// fell over and came back; the runners keep running.
func (l *liveTown) restart(t *testing.T) {
	t.Helper()
	l.stop()
	s, stop, err := StartCore(context.Background(), l.cfg)
	if err != nil {
		t.Fatal(err)
	}
	var once sync.Once
	l.srv, l.stop = s, func() { once.Do(stop) }
	t.Cleanup(l.stop)
	h := s.Handler()
	l.handler.Store(&h)
}

func startLiveTown(t *testing.T, edits ...func(*town.Config)) *liveTown {
	t.Helper()
	return startLiveTownPool(t, 0, edits...)
}

// startLiveTownPool is startLiveTown with the core's pool capped at maxConns connections (0: the
// core's own size).
func startLiveTownPool(t *testing.T, maxConns int, edits ...func(*town.Config)) *liveTown {
	t.Helper()
	dir, dbURL := testTown(t)
	coreURL := dbURL
	if maxConns > 0 {
		coreURL += map[bool]string{true: "&", false: "?"}[strings.Contains(dbURL, "?")] + fmt.Sprintf("pool_max_conns=%d", maxConns)
	}
	bin := t.TempDir()
	count := filepath.Join(bin, "count")
	// it counts its runs, and takes 4 s for anything that names slowpod
	os.WriteFile(filepath.Join(bin, "kubectl"), []byte("#!/bin/sh\necho \"run $*\" >> "+count+"\ncase \"$*\" in *slowpod*) sleep 4;; esac\necho \"kubectl $*\"\n"), 0o755)
	// a fake gh too: the real one, with a login-less hosts.yml, answered the Doctor with the
	// overseer's own GitHub login from the OS keyring
	os.WriteFile(filepath.Join(bin, "gh"), []byte("#!/bin/sh\necho \"gh $*\"\n"), 0o755)
	t.Setenv("PATH", bin+":/bin:/usr/bin")

	c, _ := town.Load(dir)
	c.Connections = map[string]town.Connection{"kube": {Tool: "kubectl", Context: "kind-x"}, "gh": {Tool: "gh"}}
	// worker steps and Mayor turns are fakes registered with the core; the local runner, in this
	// process, runs the watch scripts and brokered commands with the fake kubectl
	c.Runners[0].Serves, c.Runners[1].Serves = []string{"agents", "agents:staff"}, []string{"watches", "calls"}
	c.Runners[0].ExecutorIDs, c.Runners[1].ExecutorIDs = []string{"runner-w1"}, []string{"runner-l1"}
	for _, e := range edits {
		e(c)
	}
	if err := c.Save(dir); err != nil {
		t.Fatal(err)
	}
	for name, cn := range c.Connections { // a login for each kubectl connection
		if cn.Tool == "kubectl" {
			idDir := filepath.Join(dir, town.ConnectionDir(name))
			os.MkdirAll(idDir, 0o700)
			os.WriteFile(filepath.Join(idDir, "kubeconfig"), []byte("apiVersion: v1\n"), 0o600)
		}
	}
	os.MkdirAll(filepath.Join(dir, town.ConnectionDir("gh"), "gh"), 0o700)
	os.WriteFile(filepath.Join(dir, town.ConnectionDir("gh"), "gh", "hosts.yml"), []byte("github.com:\n    oauth_token: gho_fake\n"), 0o600)

	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	cfg := CoreConfig{Dir: dir, DatabaseURL: coreURL, Version: "test", Log: slog.New(slog.DiscardHandler), Register: registerTest}
	s, stop, err := StartCore(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	var once sync.Once
	stopOnce := func() { once.Do(stop) }
	t.Cleanup(stopOnce)
	handler := &atomic.Pointer[http.Handler]{}
	h := s.Handler()
	handler.Store(&h)
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { (*handler.Load()).ServeHTTP(w, r) }))
	t.Cleanup(ts.Close)
	t.Cleanup(cancel) // before the server closes: a runner's open claim would hold it up

	// Local runners, and docker runners that serve only watches (a local runner never does),
	// run in this process: a docker one passes its start-up check as in a container, then runs
	// its scripts on the host, unsandboxed. The town's workers runner stays out (fake steps).
	var inContainer atomic.Bool
	runner.InContainer = inContainer.Load
	rtok, _ := town.ReadSecret(dir, town.TokenFile("runner"))
	for _, r := range c.Runners {
		if r.Where != "local" && !slices.Equal(r.Serves, []string{"watches"}) {
			continue
		}
		inContainer.Store(r.Where == "docker")
		o := runner.Options{Dir: dir, Name: r.Name, DatabaseURL: dbURL, CoreURL: ts.URL, Token: rtok,
			Version: "test", Log: slog.New(slog.DiscardHandler)}
		if slices.Contains(r.Serves, "watches") {
			o.Pw = pwBinary(t)
		}
		done := make(chan error, 1)
		go func() { done <- runner.Run(ctx, o) }()
		for deadline := time.Now().Add(20 * time.Second); ; time.Sleep(100 * time.Millisecond) {
			var n int
			s.Pool.QueryRow(ctx, `select count(*) from town.defs where kind = 'runner' and doc->>'name' = $1`, r.Name).Scan(&n)
			if n == 1 {
				inContainer.Store(false)
				break
			}
			select {
			case err := <-done:
				t.Fatalf("runner %s stopped: %v", r.Name, err)
			default:
			}
			if time.Now().After(deadline) {
				t.Fatalf("runner %s never heartbeat", r.Name)
			}
		}
	}
	// the workers runner is not run: tests register fake steps. Its row says it is up, so a step
	// does not wait for a runner.
	if _, err := s.Pool.Exec(ctx, `insert into town.defs (kind, name, version, doc, live, by) values ('runner', 'runner-w1', 1,
		'{"name": "workers", "place": "docker", "serves": ["agents", "agents:staff"]}', jsonb_build_object('seen', now() + interval '1 day'), 'workers')`); err != nil {
		t.Fatal(err)
	}
	stok, _ := town.ReadSecret(dir, town.TokenFile("session"))
	return &liveTown{dir: dir, count: count, srv: s, session: client.New(ts.URL, stok), dbURL: dbURL, stop: stopOnce, url: ts.URL, cfg: cfg, handler: handler}
}

var (
	pwOnce    sync.Once
	pwPath    string
	pwErr     error
	goTool, _ = exec.LookPath("go") // at start: tests put their fake tools first on PATH
)

// pwBinary builds pw once per test run, for the tool shims of watch scripts.
func pwBinary(t *testing.T) string {
	t.Helper()
	pwOnce.Do(func() {
		dir, err := os.MkdirTemp("", "pw-test-bin-")
		if err != nil {
			pwErr = err
			return
		}
		pwPath = filepath.Join(dir, "pw")
		if out, err := exec.Command(goTool, "build", "-o", pwPath, "../../cmd/pw").CombinedOutput(); err != nil {
			pwErr = fmt.Errorf("go build pw: %v: %s", err, out)
		}
	})
	if pwErr != nil {
		t.Fatal(pwErr)
	}
	return pwPath
}

// ran is how many times the fake kubectl ran with args that hold sub.
func (l *liveTown) ran(sub string) int {
	b, _ := os.ReadFile(l.count)
	n := 0
	for _, line := range strings.Split(string(b), "\n") {
		if strings.Contains(line, sub) {
			n++
		}
	}
	return n
}

func (l *liveTown) runs() int {
	b, _ := os.ReadFile(l.count)
	return strings.Count(string(b), "run")
}
