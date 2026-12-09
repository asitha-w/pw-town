package api

import (
	"context"
	"io"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/asitha-w/pw-town/assets"
	"github.com/asitha-w/pw-town/internal/api/client"
	"github.com/asitha-w/pw-town/internal/flow"
	"github.com/asitha-w/pw-town/internal/runner"
	"github.com/asitha-w/pw-town/internal/town"
)

// stepClaude stands in for claude on a real step runner: it runs pw result the way the prompt's
// role would (twice, to show the token is dead after the first), then replays a fakeclaude fixture.
const stepClaude = `#!/bin/sh
echo run >> "$FAKE_COUNT"
for a; do last=$a; done
case "$last" in
"Write the plan"*) pw result --plan "$FAKE_PLAN" >> "$FAKE_OUT" 2>&1; echo "exit $?" >> "$FAKE_OUT" ;;
Judge*) pw result --verdict "$FAKE_VERDICT" >> "$FAKE_OUT" 2>&1; echo "exit $?" >> "$FAKE_OUT" ;;
*) if [ -n "$FAKE_RESULT" ]; then
     pw result --json "$FAKE_RESULT" >> "$FAKE_OUT" 2>&1; echo "exit $?" >> "$FAKE_OUT"
     pw result --json "$FAKE_RESULT" >> "$FAKE_OUT" 2>&1; echo "again $?" >> "$FAKE_OUT"
   fi ;;
esac
exec "$FAKECLAUDE" "$@"
`

type stepRunner struct {
	count, out, scratch string
}

func (s stepRunner) runs() int {
	b, _ := os.ReadFile(s.count)
	return strings.Count(string(b), "run")
}

// startStepRunner runs the real agent workflow (runner.Steps) in its own DBOS process, serving
// agents and agents:staff, with stepClaude as claude.
func startStepRunner(t *testing.T, l *liveTown, workerResult string) stepRunner {
	t.Helper()
	dir := t.TempDir()
	sr := stepRunner{count: filepath.Join(dir, "count"), out: filepath.Join(dir, "out"), scratch: filepath.Join(dir, "tasks")}
	claude := filepath.Join(dir, "claude")
	os.WriteFile(claude, []byte(stepClaude), 0o755)
	plan := filepath.Join(dir, "plan.yaml")
	os.WriteFile(plan, []byte("goal: why is shop slow\nsteps:\n  - {id: A, do: agent, prompt: look at the pods}\n"), 0o644)
	fake, _ := filepath.Abs("../../test/fakeclaude/claude")
	cfg, _ := town.Load(l.dir)
	rtok, _ := town.ReadSecret(l.dir, town.TokenFile("runner"))
	settings, _ := assets.FS.ReadFile("agent-settings.json")
	env := &runner.Env{Dir: l.dir, Town: cfg, Runner: cfg.Runners[0], Core: client.New(l.session.URL, rtok), Log: slog.New(slog.DiscardHandler)}
	steps := &runner.Steps{Env: env, Claude: []string{claude}, Pw: pwBinary(t), Scratch: sr.scratch, Settings: settings,
		ExtraEnv: []string{"FAKE_COUNT=" + sr.count, "FAKE_OUT=" + sr.out, "FAKE_PLAN=" + plan, "FAKECLAUDE=" + fake,
			"FAKECLAUDE_FIXTURE=finding", "FAKE_RESULT=" + workerResult,
			`FAKE_VERDICT={"verdict": "answer", "action": "none", "answer": "pods are fine", "evidence": [{"node": "system/shop", "note": "n"}], "playbook": {"none": "a one-off look"}}`}}
	f, err := flow.Launch(context.Background(), flow.Options{ExecutorID: "steps-test", DatabaseURL: l.dbURL,
		Listen: []string{flow.QueueAgents, flow.QueueStaff}, Town: cfg, Logger: slog.New(slog.DiscardHandler), Register: steps.Register})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(f.Shutdown)
	if _, err := l.srv.Pool.Exec(context.Background(), `insert into knowledge.nodes (id, type, title, updated_by) values ('system/shop', 'system', 'shop', 'test')`); err != nil {
		t.Fatal(err)
	}
	return sr
}

// TestStepOnRunner: the core dies (the handler aborts) right after the plan turn's result
// commits; the step still gets that result once and claude ran once. The worker's second pw result
// is refused; the transcript is readable through the core after the task folder is gone; usage
// is written per run.
func TestStepOnRunner(t *testing.T) {
	l := startLiveTown(t)
	ctx := context.Background()
	sr := startStepRunner(t, l, `{"finding": "pods are fine", "evidence": [{"node": "system/shop", "note": "no restarts"}], "confidence": 0.9}`)
	var once sync.Once
	l.srv.Core.Hook = func(p string) {
		if p == "result-committed" {
			once.Do(func() { panic(http.ErrAbortHandler) })
		}
	}
	_, id := openThread(t, l, "shop/step")
	if out := awaitInvestigation(t, l.srv.Core.F.Ctx, id); out.Outcome != "answered" {
		b, _ := os.ReadFile(sr.out)
		t.Fatalf("outcome %+v\n%s", out, b)
	}
	if n := sr.runs(); n != 3 {
		t.Fatalf("claude ran %d times, want 3 (plan, A, judge)", n)
	}
	out, _ := os.ReadFile(sr.out)
	if !strings.Contains(string(out), "exit 1") || !strings.Contains(string(out), "again 1") || strings.Count(string(out), "result accepted") != 2 {
		t.Fatalf("pw result outputs:\n%s", out) // the plan's pw result saw the dead core (exit 1); A's second was refused
	}
	if ents, _ := os.ReadDir(sr.scratch); len(ents) != 0 {
		t.Fatalf("task folders left: %v", ents)
	}
	work := id + ".A.1"
	req, _ := http.NewRequestWithContext(ctx, "GET", l.session.URL+"/v1/tasks/"+work+"/transcript", nil)
	stok, _ := town.ReadSecret(l.dir, town.TokenFile("session"))
	req.Header.Set("Authorization", "Bearer "+stok)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != 200 || !strings.Contains(string(body), `"type":"result"`) {
		t.Fatalf("transcript %d: %.200s", resp.StatusCode, body)
	}
	var usage int
	var state string
	l.srv.Pool.QueryRow(ctx, `select count(*) from town.record where kind = 'cost' and labels->>'investigation' = $1`, id).Scan(&usage)
	l.srv.Pool.QueryRow(ctx, `select state from town.tasks where id = $1`, work).Scan(&state)
	if usage != 3 || state != "done" {
		t.Fatalf("cost records %d, task %s", usage, state)
	}
}

// TestStepNoResult: a worker that ends without pw result fails with no-result, is retried once,
// and the judge still gets its turn.
func TestStepNoResult(t *testing.T) {
	l := startLiveTown(t)
	ctx := context.Background()
	startStepRunner(t, l, "")
	_, id := openThread(t, l, "shop/noresult")
	if out := awaitInvestigation(t, l.srv.Core.F.Ctx, id); out.Outcome != "answered" {
		t.Fatalf("outcome %+v", out)
	}
	rows, _ := l.srv.Pool.Query(ctx, `select id, state, coalesce(fail_reason, '') from town.tasks where step = 'A' order by id`)
	var got []string
	for rows.Next() {
		var a, b, c string
		rows.Scan(&a, &b, &c)
		got = append(got, strings.TrimPrefix(a, id)+" "+b+" "+c)
	}
	rows.Close()
	if strings.Join(got, ",") != ".A.1 failed no-result,.A.2 failed no-result" {
		t.Fatalf("tasks: %v", got)
	}
}
