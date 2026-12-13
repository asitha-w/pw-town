package api

import (
	"context"
	"io/fs"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/asitha-w/pw-town/internal/api/client"
	"github.com/asitha-w/pw-town/internal/flow"
	"github.com/asitha-w/pw-town/internal/runner"
	"github.com/asitha-w/pw-town/internal/town"
)

// farTown is a live town with a remote runner far, which serves calls and holds the connection
// farkube; the local runner holds kube and gh. far is not joined yet.
func farTown(t *testing.T) *liveTown {
	t.Helper()
	return startLiveTown(t, func(c *town.Config) {
		c.Runners = append(c.Runners, town.Runner{Name: "far", Where: "remote", Serves: []string{"calls"}, ExecutorIDs: []string{"runner-f1"}})
		c.Connections["farkube"] = town.Connection{Tool: "kubectl", Context: "kind-far", Runner: "far"}
	})
}

// joinFar gives far a registration token from the session, joins it into a fresh folder with the
// login of farkube, and returns the folder and a client with far's credential.
func joinFar(t *testing.T, l *liveTown) (string, *client.Client) {
	t.Helper()
	var inv client.Invite
	if err := post(context.Background(), l.session, "/v1/runners/far/invite", nil, &inv); err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	if _, err := runner.Join(context.Background(), dir, l.url, inv.Token); err != nil {
		t.Fatal(err)
	}
	if err := town.WriteConnection(dir, "farkube", "kubectl", []byte("apiVersion: v1\n")); err != nil {
		t.Fatal(err)
	}
	_, cred, err := runner.LoadFolder(dir)
	if err != nil {
		t.Fatal(err)
	}
	return dir, client.New(l.url, cred)
}

// runFar runs the remote runner of dir until the returned stop, and waits for its first heartbeat.
func runFar(t *testing.T, l *liveTown, dir string) func() {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- runner.RunRemote(ctx, dir, "test", slog.New(slog.DiscardHandler)) }()
	t.Cleanup(cancel)
	for deadline := time.Now().Add(20 * time.Second); ; time.Sleep(100 * time.Millisecond) {
		var n int
		l.srv.Pool.QueryRow(ctx, `select count(*) from town.defs where kind = 'runner' and name = 'runner-f1' and (live->>'seen')::timestamptz > now() - interval '5 seconds'`).Scan(&n)
		if n == 1 {
			return func() { cancel(); <-done }
		}
		select {
		case err := <-done:
			t.Fatalf("runner far stopped: %v", err)
		default:
		}
		if time.Now().After(deadline) {
			t.Fatal("runner far never heartbeat")
		}
	}
}

// callRecord is a call's state and the runner its record names.
func callRecord(t *testing.T, l *liveTown, id string) (string, string) {
	t.Helper()
	var state, by string
	l.srv.Pool.QueryRow(context.Background(), `select coalesce(labels->>'state', ''), coalesce(labels->>'runner', '') from town.record
		where kind = $1 and labels->>'call' = $2`, flow.RecordCall, id).Scan(&state, &by)
	return state, by
}

// awaitDone asks for a call again until it is no longer running.
func awaitDone(t *testing.T, c *client.Client, id string) client.Call {
	t.Helper()
	for deadline := time.Now().Add(90 * time.Second); time.Now().Before(deadline); {
		var out client.Call
		if _, err := c.Do(context.Background(), "GET", "/v1/calls/"+id, nil, &out); err == nil && out.State != "running" {
			return out
		}
		time.Sleep(200 * time.Millisecond)
	}
	t.Fatalf("call %s still running", id)
	return client.Call{}
}

func shortCallWait(t *testing.T) {
	old := CallWait
	CallWait = time.Second
	t.Cleanup(func() { CallWait = old })
}

// A remote runner holds a URL, its credential and the logins it holds, nothing else: no database
// address, no database password, no DBOS. It carries a call over the API and the record names it.
func TestRemoteRunnerCarriesACall(t *testing.T) {
	l := farTown(t)
	dir, _ := joinFar(t, l)
	if n := reflect.TypeFor[runner.Folder]().NumField(); n != 2 {
		t.Fatalf("a remote runner's folder holds %d fields, want 2 (the URL and its name)", n)
	}
	var secrets []string // every database password of the town, and its URL
	for _, role := range []string{"postgres", "pw_core", "pw_dbos"} {
		pw, _ := town.ReadSecret(l.dir, town.DBPasswordFile(role))
		secrets = append(secrets, pw)
	}
	stok, _ := town.ReadSecret(l.dir, town.TokenFile("session"))
	rtok, _ := town.ReadSecret(l.dir, town.TokenFile("runner"))
	secrets = append(secrets, "postgres://", stok, rtok)
	var files []string
	filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err == nil && !d.IsDir() {
			rel, _ := filepath.Rel(dir, p)
			files = append(files, rel)
			b, _ := os.ReadFile(p)
			for _, s := range secrets {
				if s != "" && strings.Contains(string(b), s) {
					t.Errorf("%s holds a database address, password or another token", rel)
				}
			}
		}
		return nil
	})
	if strings.Join(files, ",") != ".pw/secrets/connection/farkube/kubeconfig,.pw/secrets/runners/far,runner.json" {
		t.Errorf("the runner's folder holds %v", files)
	}
	for _, k := range []string{"PW_DB_HOST", "PW_DB_PORT", "PW_TOKEN", "PW_CORE_URL"} {
		t.Setenv(k, "")
		os.Unsetenv(k)
	}
	runFar(t, l, dir)
	out := brokerAsk(t, l.session, client.Call{Connection: "farkube", Tool: "kubectl", Argv: []string{"get", "pods"}})
	if out.State != "done" || out.Runner != "far" || !strings.Contains(out.Stdout, "kubectl get pods --context kind-far") {
		t.Fatalf("a call through farkube: %+v", out)
	}
	if state, by := callRecord(t, l, out.ID); state != "done" || by != "far" {
		t.Errorf("its record: state %q runner %q, want done by far", state, by)
	}
}

// A registration token works once, for one hour, and only the session issues one, for a runner of
// town.yaml that can hold logins.
func TestRegistrationToken(t *testing.T) {
	l := farTown(t)
	var inv client.Invite
	if err := post(context.Background(), l.session, "/v1/runners/far/invite", nil, &inv); err != nil || !strings.HasPrefix(inv.Token, "pwi_") {
		t.Fatalf("invite: %v %+v", err, inv)
	}
	anon := client.New(l.url, "")
	var j client.Joined
	if err := post(context.Background(), anon, "/v1/runners/join", map[string]string{"token": inv.Token}, &j); err != nil || j.Runner != "far" || !strings.HasPrefix(j.Credential, "pwc_") {
		t.Fatalf("join: %v %+v", err, j)
	}
	if code := status(t, post(context.Background(), anon, "/v1/runners/join", map[string]string{"token": inv.Token}, nil)); code != http.StatusUnauthorized {
		t.Errorf("a registration token used twice: %d", code)
	}
	post(context.Background(), l.session, "/v1/runners/far/invite", nil, &inv)
	sqlExec(t, l.srv, `update town.runners set invite_until = now() - interval '1 second'`)
	if code := status(t, post(context.Background(), anon, "/v1/runners/join", map[string]string{"token": inv.Token}, nil)); code != http.StatusUnauthorized {
		t.Errorf("an expired registration token: %d", code)
	}
	var stored int
	l.srv.Pool.QueryRow(context.Background(), `select count(*) from town.runners where invite = $1 or credential = $2 or invite = $3`,
		inv.Token, j.Credential, HashToken(inv.Token)).Scan(&stored)
	if stored != 1 { // the expired one's hash only; no token itself
		t.Errorf("town.runners holds %d rows naming a token or its hash, want the one hash", stored)
	}
	if code := status(t, post(context.Background(), l.session, "/v1/runners/workers/invite", nil, nil)); code != http.StatusNotFound {
		t.Errorf("a registration token for a docker runner: %d", code)
	}
	if code := status(t, post(context.Background(), client.New(l.url, j.Credential), "/v1/runners/far/invite", nil, nil)); code != http.StatusForbidden {
		t.Errorf("a runner's credential issued a registration token: %d", code)
	}
}

// A runner's credential claims and reports the calls of the connections its runner holds, and
// reaches nothing else: not the record, the inbox, knowledge, the page's data, a session route or
// the runner token's routes; not another runner's work. The runner token cannot use it routes.
func TestRunnerCredentialReach(t *testing.T) {
	l := farTown(t)
	_, far := joinFar(t, l)
	var who client.Principal
	if _, err := far.Do(context.Background(), "GET", "/v1/whoami", nil, &who); err != nil || who.Caller != Runner || who.Runner != "far" {
		t.Fatalf("whoami: %v %+v", err, who)
	}
	for _, r := range [][2]string{{"GET", "/v1/records/record-1"}, {"GET", "/v1/inbox"}, {"GET", "/v1/know/find?q=x"}, {"GET", "/v1/know/nodes"},
		{"GET", "/v1/townhall"}, {"GET", "/v1/work"}, {"POST", "/v1/work"}, {"POST", "/v1/calls"}, {"GET", "/v1/connections"}, {"GET", "/v1/runners"},
		{"POST", "/v1/runners/far/revoke"}, {"POST", "/v1/stop"}, {"POST", "/v1/runs/x/claim"}, {"POST", "/v1/health"}, {"GET", "/v1/problems"}} {
		if _, err := far.Do(context.Background(), r[0], r[1], map[string]any{}, nil); status(t, err) != http.StatusForbidden {
			t.Errorf("a runner's credential on %s %s: %v", r[0], r[1], err)
		}
	}
	rtok, _ := town.ReadSecret(l.dir, town.TokenFile("runner"))
	if code := status(t, post(context.Background(), client.New(l.url, rtok), "/v1/runners/self/claim", nil, nil)); code != http.StatusForbidden {
		t.Errorf("the runner token claimed a call: %d", code)
	}
	sqlExec(t, l.srv, `insert into town.handoffs (id, runner, body, state, claim_by, due) values
		('call-a.command', 'local-two', '{"argv": ["kubectl", "get", "pods"]}', 'queued', now() + interval '1 hour', now() + interval '1 hour'),
		('call-b.command', 'local-two', '{"argv": ["kubectl", "get", "pods"]}', 'claimed', now() + interval '1 hour', now() + interval '1 hour')`)
	ClaimWait = time.Second
	t.Cleanup(func() { ClaimWait = 20 * time.Second })
	if code, err := far.Do(context.Background(), "POST", "/v1/runners/self/claim", nil, nil); err != nil || code != http.StatusNoContent {
		t.Errorf("far claimed another runner's call: %d %v", code, err)
	}
	var taken map[string]bool
	if err := post(context.Background(), far, "/v1/runners/self/handoffs/call-b.command", flow.CallOut{State: "done"}, &taken); err != nil || taken["taken"] {
		t.Errorf("far reported another runner's call: %v %v", err, taken)
	}
}

// A call goes only to the runner that holds its connection: while far is away its call waits, the
// local runner never takes it, and asking again says what it waits for; when far comes, it runs.
// Every carried call names its runner.
func TestCallGoesToItsHolder(t *testing.T) {
	shortCallWait(t)
	l := farTown(t)
	dir, _ := joinFar(t, l)
	out := brokerAsk(t, l.session, client.Call{Connection: "farkube", Tool: "kubectl", Argv: []string{"get", "nodes"}})
	for range 10 { // the core hands it over within a second or two
		if out.State != "running" || strings.Contains(out.Rule, "waiting for runner far") {
			break
		}
		l.session.Do(context.Background(), "GET", "/v1/calls/"+out.ID, nil, &out)
	}
	if out.State != "running" || !strings.Contains(out.Rule, "waiting for runner far, last seen") {
		t.Fatalf("a call for an away runner: %+v", out)
	}
	local := brokerAsk(t, l.session, client.Call{Connection: "kube", Tool: "kubectl", Argv: []string{"get", "pods"}})
	if local = awaitDone(t, l.session, local.ID); local.State != "done" || local.Runner != "local" {
		t.Fatalf("a call through kube: %+v", local)
	}
	time.Sleep(2 * time.Second)
	if n := l.ran("get nodes"); n != 0 {
		t.Fatalf("far's call ran %d times while far was away", n)
	}
	runFar(t, l, dir)
	if got := awaitDone(t, l.session, out.ID); got.State != "done" || got.Runner != "far" || !strings.Contains(got.Stdout, "--context kind-far") {
		t.Fatalf("the call when far came: %+v", got)
	}
	if state, by := callRecord(t, l, out.ID); state != "done" || by != "far" || l.ran("get nodes") != 1 {
		t.Errorf("its record: %q by %q; it ran %d times", state, by, l.ran("get nodes"))
	}
}

// A revoked runner gets nothing more, and the call it had claimed is lost, never run: not by it,
// and not by it again after it is admitted anew.
func TestRevokedRunner(t *testing.T) {
	shortCallWait(t)
	l := farTown(t)
	_, far := joinFar(t, l)
	out := brokerAsk(t, l.session, client.Call{Connection: "farkube", Tool: "kubectl", Argv: []string{"get", "pod", "revoked-one"}})
	var h flow.Handoff
	if _, err := far.Do(context.Background(), "POST", "/v1/runners/self/claim", nil, &h); err != nil || h.ID != out.ID {
		t.Fatalf("claim: %v %+v", err, h)
	}
	if err := post(context.Background(), l.session, "/v1/runners/far/revoke", nil, nil); err != nil {
		t.Fatal(err)
	}
	if got := awaitDone(t, l.session, out.ID); got.State != "lost" || !strings.Contains(got.Rule, "revoked") {
		t.Fatalf("the claimed call of a revoked runner: %+v", got)
	}
	if code := status(t, post(context.Background(), far, "/v1/runners/self/handoffs/"+out.ID+".command", flow.CallOut{State: "done"}, nil)); code != http.StatusUnauthorized {
		t.Errorf("a revoked credential reported an outcome: %d", code)
	}
	if code := status(t, post(context.Background(), far, "/v1/runners/self/claim", nil, nil)); code != http.StatusUnauthorized {
		t.Errorf("a revoked credential claimed: %d", code)
	}
	dir, _ := joinFar(t, l)
	runFar(t, l, dir)
	time.Sleep(2 * time.Second)
	if state, _ := callRecord(t, l, out.ID); state != "lost" || l.ran("revoked-one") != 0 {
		t.Errorf("after far joined again: record %q, it ran %d times", state, l.ran("revoked-one"))
	}
}

// A core that restarts while a remote runner carries a call loses nothing and runs nothing twice:
// the runner keeps its outcome until the new core takes it.
func TestCoreRestartsWhileACallIsCarried(t *testing.T) {
	shortCallWait(t)
	l := farTown(t)
	dir, _ := joinFar(t, l)
	runFar(t, l, dir)
	out := brokerAsk(t, l.session, client.Call{Connection: "farkube", Tool: "kubectl", Argv: []string{"get", "pod", "slowpod"}})
	for deadline := time.Now().Add(20 * time.Second); ; time.Sleep(50 * time.Millisecond) {
		var state string
		l.srv.Pool.QueryRow(context.Background(), `select state from town.handoffs where id = $1`, out.ID+".command").Scan(&state)
		if state == "claimed" {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("far never claimed the call")
		}
	}
	l.restart(t)
	if got := awaitDone(t, l.session, out.ID); got.State != "done" || got.Runner != "far" || !strings.Contains(got.Stdout, "slowpod") {
		t.Fatalf("the call across a core restart: %+v", got)
	}
	if state, by := callRecord(t, l, out.ID); state != "done" || by != "far" || l.ran("slowpod") != 1 {
		t.Errorf("its record: %q by %q; it ran %d times, want once", state, by, l.ran("slowpod"))
	}
}

// A call through a connection held on another machine runs in an empty folder there: a file of
// the worker's folder is refused, as it is anywhere outside a work folder. The same call through
// the local runner reads it.
func TestRemoteCallSeesNoWorkFolder(t *testing.T) {
	l := farTown(t)
	dir, _ := joinFar(t, l)
	runFar(t, l, dir)
	run, worker := brokerRun(t, l, "kube", "farkube")
	file := filepath.Join(l.dir, town.WorkDir, run, "pod.yaml")
	os.WriteFile(file, []byte("kind: Pod\n"), 0o644)
	if out := brokerAsk(t, worker, client.Call{Connection: "kube", Tool: "kubectl", Argv: []string{"get", "-f", file}}); out.State != "done" {
		t.Fatalf("a file of the work folder through the local runner: %+v", out)
	}
	if out := brokerAsk(t, worker, client.Call{Connection: "farkube", Tool: "kubectl", Argv: []string{"get", "-f", file}}); out.State != "refused" ||
		!strings.Contains(out.Rule, "does not see your work folder") || out.Runner != "far" {
		t.Fatalf("a file of the work folder through far: %+v", out)
	}
}

// A runner reaches a town on another machine over https only.
func TestPlainHTTPRefused(t *testing.T) {
	for u, ok := range map[string]bool{"https://town.example.org": true, "http://127.0.0.1:7480": true, "http://localhost:7480": true, "http://[::1]:7480": true,
		"http://town.example.org": false, "http://10.0.0.5:7480": false, "ftp://town.example.org": false, "town.example.org": false} {
		if err := client.Reachable(u); (err == nil) != ok {
			t.Errorf("%s: %v, want ok %v", u, err, ok)
		}
	}
	if _, err := runner.Join(context.Background(), t.TempDir(), "http://town.example.org", "pwi_x"); err == nil || !strings.Contains(err.Error(), "https only") {
		t.Errorf("join over plain http: %v", err)
	}
}
