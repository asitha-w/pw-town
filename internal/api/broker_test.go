package api

import (
	"context"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/dbos-inc/dbos-transact-golang/dbos"

	"github.com/asitha-w/pw-town/internal/api/client"
	"github.com/asitha-w/pw-town/internal/flow"
	"github.com/asitha-w/pw-town/internal/town"
)

// brokerRun starts one worker run of a Work whose step holds uses, as a runner would, and returns
// its id, a client with its run token and its work folder. The run stays pending until the test ends.
func brokerRun(t *testing.T, l *liveTown, uses ...string) (string, *client.Client, string) {
	t.Helper()
	cfg, err := town.Load(l.dir)
	if err != nil {
		t.Fatal(err)
	}
	rtok, _ := town.ReadSecret(l.dir, town.TokenFile("runner"))
	rc := client.New(l.url, rtok)
	toks, release := make(chan string, 1), make(chan struct{})
	step := func(ctx dbos.Context, in flow.StepIn) (flow.StepOut, error) {
		run, _ := dbos.GetWorkflowID(ctx)
		var claim struct {
			Token string `json:"token"`
		}
		rc.Do(ctx, "POST", "/v1/runs/"+run+"/claim", map[string]string{"executor": dbos.GetExecutorID(ctx)}, &claim)
		toks <- claim.Token
		<-release
		return flow.StepOut{Outcome: "failed", Reason: "test"}, nil
	}
	f, err := flow.Launch(context.Background(), flow.Options{ExecutorID: "broker-steps", DatabaseURL: l.dbURL, Listen: []string{flow.QueueAgents},
		Town: cfg, Logger: slog.New(slog.DiscardHandler), Register: func(d dbos.Context) { dbos.RegisterWorkflow(d, step, dbos.WithWorkflowName(flow.WfAgent)) }})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(f.Shutdown)
	t.Cleanup(func() { close(release) })
	run := "work_t1.A.1"
	if _, err := dbos.Enqueue[flow.StepOut](l.srv.Core.F.Ctx, flow.QueueAgents, flow.WfAgent, flow.StepIn{Run: run, Kind: "worker"},
		dbos.WithEnqueueWorkflowID(run), dbos.WithEnqueueAttributes(map[string]any{"kind": flow.WfAgent, "work": "work_t1", "step": "A", "uses": uses})); err != nil {
		t.Fatal(err)
	}
	select {
	case tok := <-toks:
		work := filepath.Join(l.dir, town.WorkDir, town.RunFolder(run, tok, "work"))
		os.MkdirAll(work, 0o777)
		return run, client.New(l.url, tok), work
	case <-time.After(60 * time.Second):
		t.Fatal("the run never started")
	}
	return "", nil, ""
}

func brokerAsk(t *testing.T, c *client.Client, in client.Call) client.Call {
	t.Helper()
	var out client.Call
	if _, err := c.Do(context.Background(), "POST", "/v1/calls", in, &out); err != nil {
		t.Fatalf("%+v: %v", in, err)
	}
	return out
}

// TestBroker: a worker reaches a system only by asking the broker, which runs only what the
// worker's step holds, with no shell, never what a never list names, and records every call itself:
// the intent before the command runs, the outcome after.
// A brokered call answers within what the client waits: a longer CallWait cut every slow call
// with "core unreachable" while the command still ran.
func TestCallWaitFitsTheClient(t *testing.T) {
	if CallWait > client.MaxWait {
		t.Fatalf("CallWait %s is longer than the client's MaxWait %s", CallWait, client.MaxWait)
	}
}

func TestBroker(t *testing.T) {
	l := startLiveTown(t)
	run, worker, _ := brokerRun(t, l, "kube")
	// the fake kubectl writes each argv it runs; get events waits for the gate
	ran, gate := filepath.Join(t.TempDir(), "ran"), filepath.Join(t.TempDir(), "gate")
	os.WriteFile(filepath.Join(filepath.Dir(l.count), "kubectl"), []byte("#!/bin/sh\ncase \"$*\" in *events*) while [ ! -e "+gate+
		" ]; do sleep 0.1; done ;; esac\necho \"$*\" >> "+ran+"\necho \"kubectl $*\"\n"), 0o755)
	never := func() {
		t.Helper()
		if b, _ := os.ReadFile(ran); strings.Contains(string(b), "delete") || strings.Contains(string(b), "pr list") {
			t.Fatalf("a refused command ran:\n%s", b)
		}
	}
	call := func(id string) map[string]any {
		var labels, body map[string]any
		if err := l.srv.Pool.QueryRow(context.Background(), `select labels, body from town.record where kind = 'call' and labels->>'call' = $1`,
			id).Scan(&labels, &body); err != nil {
			t.Fatalf("no record of %s: %v", id, err)
		}
		labels["body"] = body
		return labels
	}

	t.Run("a step uses only its connections", func(t *testing.T) {
		c := brokerAsk(t, worker, client.Call{Tool: "kubectl", Argv: []string{"get", "pods"}})
		if c.State != "done" || *c.ExitCode != 0 || !strings.Contains(c.Stdout, "kubectl get pods --context kind-x") {
			t.Fatalf("%+v", c)
		}
		if r := call(c.ID); r["connection"] != "kube" || r["state"] != "done" || r["refused"] != "no" {
			t.Fatalf("record %v", r)
		}
		for _, in := range []client.Call{{Connection: "gh", Tool: "gh", Argv: []string{"pr", "list"}}, {Tool: "gh", Argv: []string{"pr", "list"}},
			{Connection: "gh", Tool: "git", Argv: []string{"push", "origin", "x"}}} {
			if c := brokerAsk(t, worker, in); c.State != "refused" || call(c.ID)["refused"] != "yes" {
				t.Errorf("%+v: %+v", in, c)
			}
		}
		never()
	})

	t.Run("an argv, no shell, the connection's tool first", func(t *testing.T) {
		for _, argv := range [][]string{{"env", "kubectl", "delete", "pod", "x"}, {"sh", "-c", "kubectl delete pod x"},
			{"/usr/bin/kubectl", "get", "pods"}, {"timeout", "5", "kubectl", "delete", "pod", "x"}} {
			c := brokerAsk(t, worker, client.Call{Connection: "kube", Tool: argv[0], Argv: argv[1:]})
			if c.State != "refused" || !strings.Contains(c.Rule, "first word") {
				t.Errorf("%v: %+v", argv, c)
			}
		}
		never()
	})

	t.Run("the never list is checked on the argv and the refusal recorded", func(t *testing.T) {
		c := brokerAsk(t, worker, client.Call{Tool: "kubectl", Argv: []string{"delete", "-n", "shop", "pod", "web-1"}, Reason: "clean up"})
		r := call(c.ID)
		body, _ := r["body"].(map[string]any)
		if c.State != "refused" || c.Rule != "never: kubectl delete" || r["refused"] != "yes" || r["state"] != "refused" ||
			body["rule"] != "never: kubectl delete" || body["reason"] != "clean up" {
			t.Fatalf("%+v, record %v", c, r)
		}
		never()
	})

	t.Run("recorded before it runs, completed after", func(t *testing.T) {
		old := CallWait
		CallWait = time.Millisecond // answers "running" at once, before the call is even recorded
		t.Cleanup(func() { CallWait = old })
		c := brokerAsk(t, worker, client.Call{Tool: "kubectl", Argv: []string{"get", "events"}})
		if c.State != "running" || c.ID == "" {
			t.Fatalf("%+v", c)
		}
		// the call workflow waits for the core queue's poll before it records: "running" can come first
		eventually(t, 10*time.Second, "the call's record", func() bool {
			return records(t, l, `kind = 'call' and labels->>'call' = $1`, c.ID) == 1
		})
		r := call(c.ID)
		if b, _ := os.ReadFile(ran); r["state"] != "running" || r["body"].(map[string]any)["exit_code"] != nil || strings.Contains(string(b), "events") {
			t.Fatalf("before it ran: record %v, ran %s", r, b)
		}
		var other client.Call
		if _, err := worker.Do(context.Background(), "GET", "/v1/calls/call-00000000000000000000000000", nil, &other); err == nil {
			t.Fatal("a run read a call that is not its own")
		}
		os.WriteFile(gate, nil, 0o644)
		CallWait = client.MaxWait
		if _, err := worker.Do(context.Background(), "GET", "/v1/calls/"+c.ID, nil, &c); err != nil || c.State != "done" ||
			!strings.Contains(c.Stdout, "kubectl get events") {
			t.Fatalf("%+v %v", c, err)
		}
		r = call(c.ID)
		if body, _ := r["body"].(map[string]any); r["state"] != "done" || body["exit_code"] != float64(0) ||
			!strings.Contains(body["stdout"].(string), "get events") {
			t.Fatalf("after it ran: record %v", r)
		}
		if n := records(t, l, `kind = 'call' and run = $1`, run); n != 10 {
			t.Fatalf("%d call records of the run, want 10", n)
		}
	})

	t.Run("no token writes a call record", func(t *testing.T) {
		before := records(t, l, `kind = 'call'`)
		for _, c := range []*client.Client{worker, l.session} {
			st, err := c.Do(context.Background(), "POST", "/v1/calls/record", map[string]any{"id": "call-forged", "command": "kubectl get nodes"}, nil)
			if err == nil || st != http.StatusNotFound && st != http.StatusMethodNotAllowed {
				t.Errorf("POST /v1/calls/record: %d %v", st, err)
			}
		}
		if records(t, l, `kind = 'call'`) != before {
			t.Fatal("a call record was written")
		}
	})

	t.Run("the kill switch", func(t *testing.T) {
		if err := post(context.Background(), l.session, "/v1/stop", map[string]bool{"all": false}, nil); err != nil {
			t.Fatal(err)
		}
		var c client.Call
		if _, err := worker.Do(context.Background(), "POST", "/v1/calls", client.Call{Tool: "kubectl", Argv: []string{"get", "pods"}}, &c); err == nil &&
			c.State != "refused" {
			t.Fatalf("a worker's call while stopped: %+v", c)
		}
		if c := brokerAsk(t, l.session, client.Call{Tool: "kubectl", Argv: []string{"get", "pods"}}); c.State != "done" {
			t.Fatalf("the session's call while stopped without --all: %+v", c)
		}
		post(context.Background(), l.session, "/v1/stop", map[string]bool{"all": true}, nil)
		if c := brokerAsk(t, l.session, client.Call{Tool: "kubectl", Argv: []string{"get", "pods"}}); c.State != "refused" || !strings.Contains(c.Rule, "stopped") {
			t.Fatalf("the session's call while stopped --all: %+v", c)
		}
		post(context.Background(), l.session, "/v1/start", nil, nil)
	})
}
