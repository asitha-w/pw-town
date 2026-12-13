package api

import (
	"bytes"
	"compress/gzip"
	"context"
	"fmt"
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

// stepClaude stands in for claude on a real step runner: it runs pw the way the prompt's agent
// would, writing each command's exit code to $FAKE_OUT, then replays a fakeclaude fixture. A worker
// whose prompt says [ask] asks a question (and once more, refused: the run parked), and its
// continuation answers; any other worker submits its result twice (the second refused). A judge
// with a parked worker replies to it; otherwise it gives $FAKE_VERDICT. Each run first saves the
// token it was given, so the test can try it after the run is over.
const stepClaude = `#!/bin/sh
echo run >> "$FAKE_COUNT"
echo "$PW_TOKEN" >> "$FAKE_TOKENS"
for a; do last=$a; done
case "$last" in
"Write the plan"*"[ask]"*) pw result --plan "$FAKE_PLAN.ask" >> "$FAKE_OUT" 2>&1; echo "plan $?" >> "$FAKE_OUT" ;;
"Write the plan"*) pw result --plan "$FAKE_PLAN" >> "$FAKE_OUT" 2>&1; echo "plan $?" >> "$FAKE_OUT" ;;
Judge*"is parked and asks"*) pw result --verdict more --why "the Work says it" --reply A="shop-eu" >> "$FAKE_OUT" 2>&1; echo "reply $?" >> "$FAKE_OUT" ;;
Judge*) pw result --verdict "$FAKE_VERDICT" >> "$FAKE_OUT" 2>&1; echo "verdict $?" >> "$FAKE_OUT" ;;
*"## Reply (from mayor"*) pw result --json "$FAKE_RESULT" >> "$FAKE_OUT" 2>&1; echo "continued $?" >> "$FAKE_OUT" ;;
*"[ask]"*) pw question "Which namespace runs it?" --notes "nothing gathered yet" >> "$FAKE_OUT" 2>&1; echo "question $?" >> "$FAKE_OUT"
   pw question "again?" --notes "n" >> "$FAKE_OUT" 2>&1; echo "question again $?" >> "$FAKE_OUT" ;;
*) pw result --json "$FAKE_RESULT" >> "$FAKE_OUT" 2>&1; echo "result $?" >> "$FAKE_OUT"
   pw result --json "$FAKE_RESULT" >> "$FAKE_OUT" 2>&1; echo "again $?" >> "$FAKE_OUT" ;;
esac
exec "$FAKECLAUDE" "$@"
`

type stepRunner struct{ count, out, tokens, scratch string }

func (s stepRunner) runs() int {
	b, _ := os.ReadFile(s.count)
	return strings.Count(string(b), "run")
}

func (s stepRunner) said() string {
	b, _ := os.ReadFile(s.out)
	return string(b)
}

// startStepRunner runs the real agent workflow (runner.Steps) in its own DBOS process, serving
// agents and agents:staff, with stepClaude as claude and the real pw.
func startStepRunner(t *testing.T, l *liveTown) stepRunner {
	t.Helper()
	dir := t.TempDir()
	sr := stepRunner{count: filepath.Join(dir, "count"), out: filepath.Join(dir, "out"), tokens: filepath.Join(dir, "tokens"), scratch: filepath.Join(dir, "runs")}
	claude := filepath.Join(dir, "claude")
	os.WriteFile(claude, []byte(stepClaude), 0o755)
	plan := filepath.Join(dir, "plan.yaml")
	os.WriteFile(plan, []byte("goal: why is shop slow\nsteps:\n  - {id: A, do: agent, prompt: look at the pods}\n"), 0o644)
	os.WriteFile(plan+".ask", []byte("goal: where does checkout run\nsteps:\n  - {id: A, do: agent, prompt: \"[ask] find where checkout runs\"}\n"), 0o644)
	fake, _ := filepath.Abs("../../test/fakeclaude/claude")
	cfg, _ := town.Load(l.dir)
	rtok, _ := town.ReadSecret(l.dir, town.TokenFile("runner"))
	settings, _ := assets.FS.ReadFile("agent-settings.json")
	env := &runner.Env{Dir: l.dir, Town: cfg, Runner: cfg.Runners[0], Executor: "steps-test", Core: client.New(l.url, rtok), Log: slog.New(slog.DiscardHandler)}
	steps := &runner.Steps{Env: env, Claude: []string{claude}, Pw: pwBinary(t), Scratch: sr.scratch, Settings: settings,
		ExtraEnv: []string{"FAKE_COUNT=" + sr.count, "FAKE_OUT=" + sr.out, "FAKE_TOKENS=" + sr.tokens, "FAKE_PLAN=" + plan, "FAKECLAUDE=" + fake,
			"FAKECLAUDE_FIXTURE=finding", `FAKE_RESULT={"finding": "pods are fine", "evidence": [{"node": "system/shop", "note": "no restarts"}], "confidence": 0.9}`,
			`FAKE_VERDICT={"verdict": "answer", "action": "none", "answer": "pods are fine", "evidence": [{"node": "system/shop", "note": "n"}], "playbook": {"none": "a one-off look"}}`}}
	f, err := flow.Launch(context.Background(), flow.Options{ExecutorID: "steps-test", DatabaseURL: l.dbURL,
		Listen: []string{flow.QueueAgents, flow.QueueStaff}, Town: cfg, Logger: slog.New(slog.DiscardHandler), Register: steps.Register})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(f.Shutdown)
	return sr
}

// TestRunnerSteps: the runner's own step code runs a Work's agents with fakeclaude. The core dies
// right after the plan's result commits and the run still gets it once; a worker's second pw
// result is refused; a worker's question parks it, its token dies, the Mayor replies and a
// continuation finishes the step; transcripts and cost records are kept; a run's token is refused
// once the run is over and when forged; a watch run's token may make calls and read knowledge, and
// nothing else.
func TestRunnerSteps(t *testing.T) {
	l := startLiveTown(t)
	ctx, pool := context.Background(), l.srv.Pool
	if _, err := pool.Exec(ctx, `insert into knowledge.nodes (id, type, title, updated_by) values ('system/shop', 'system', 'shop', 'test')`); err != nil {
		t.Fatal(err)
	}
	sr := startStepRunner(t, l)
	var once sync.Once
	l.srv.Core.Hook = func(p string) {
		if p == "result-committed" {
			once.Do(func() { panic(http.ErrAbortHandler) })
		}
	}
	id, _ := ask(t, l, "why is shop slow")
	if out := awaitWork(t, l, id); out.Outcome != "answered" {
		t.Fatalf("outcome %+v\n%s", out, sr.said())
	}
	said := sr.said()
	if n := sr.runs(); n != 3 || !strings.Contains(said, "plan 1") || !strings.Contains(said, "result 0") || !strings.Contains(said, "again 4") ||
		!strings.Contains(said, "verdict 0") {
		t.Fatalf("claude ran %d times (want 3: plan, A, judge); pw said:\n%s", n, said) // the plan's pw result saw the dead core
	}
	if ents, _ := os.ReadDir(sr.scratch); len(ents) != 0 {
		t.Fatalf("run folders left: %v", ents)
	}
	body, err := l.session.Raw(ctx, "/v1/runs/"+id+".A.1/transcript?file=stream")
	if err != nil || !strings.Contains(string(body), `"type":"result"`) {
		t.Fatalf("transcript: %v %.200s", err, body)
	}
	// a transcript the core cannot keep is an error to the runner, never a silent 204
	in := filepath.Join(l.dir, ".pw", "state", "runs", id+".A.1", "stderr.gz")
	os.Remove(in)
	os.MkdirAll(in, 0o755)
	var gz bytes.Buffer
	zw := gzip.NewWriter(&gz)
	zw.Write([]byte("x"))
	zw.Close()
	rtok, _ := town.ReadSecret(l.dir, town.TokenFile("runner"))
	if err := client.New(l.url, rtok).Put(ctx, "/v1/runs/"+id+".A.1/transcript?file=stderr", "application/gzip", gz.Bytes()); err == nil {
		t.Fatal("a transcript that could not be written was taken")
	}
	if n := records(t, l, `kind = 'cost' and work = $1`, id); n != 3 {
		t.Fatalf("cost records %d, want one per run", n)
	}

	// every token a run was given is dead once its run is over; a forged one never worked
	b, _ := os.ReadFile(sr.tokens)
	toks := strings.Fields(string(b))
	if len(toks) != 3 {
		t.Fatalf("tokens %d", len(toks))
	}
	for _, tok := range append(toks, "pwt_"+fmt.Sprintf("%x", id+".A.1")+"_0000") {
		if _, err := client.New(l.url, tok).Do(ctx, http.MethodGet, "/v1/whoami", nil, nil); status(t, err) != http.StatusUnauthorized {
			t.Fatalf("token %.20s…: %v", tok, err)
		}
	}

	// a question parks the step; the Mayor answers and a continuation finishes it
	l.srv.Core.Hook = nil
	q, _ := ask(t, l, "[ask] where does checkout run")
	if out := awaitWork(t, l, q); out.Outcome != "answered" {
		t.Fatalf("outcome %+v\n%s", out, sr.said())
	}
	said = sr.said()
	for _, want := range []string{"Recorded. Stop now.", "question 0", "question again 4", "reply 0", "continued 0"} {
		if !strings.Contains(said, want) {
			t.Fatalf("pw said no %q:\n%s", want, said)
		}
	}
	if n := records(t, l, `kind = 'unit' and name = 'ask' and work = $1`, q); n != 0 {
		t.Fatalf("the Mayor's reply went through the overseer: %d waits", n)
	}

	// a watch run's token: calls and knowledge reads, nothing else
	pw := pwBinary(t)
	addWatch(t, l, "scope", 1, "active", "#!/bin/sh\n# pw-watch: scope\n# every: 1m\n"+
		pw+" know find shop >/dev/null 2>&1; echo \"find $?\"\n"+
		pw+" result --json '{}' >/dev/null 2>&1; echo \"result $?\"\n"+
		pw+" know log system/shop \"a line\" >/dev/null 2>&1; echo \"log $?\"\n")
	run := tick(t, l, flow.WatchTickIn{Name: "scope", Kind: "tick"})
	var out string
	pool.QueryRow(ctx, `select body->>'output' from town.record where kind = 'watch' and run = $1`, run).Scan(&out)
	if !strings.Contains(out, "find 0") || !strings.Contains(out, "result 4") || !strings.Contains(out, "log 4") {
		t.Fatalf("a watch run's pw:\n%s", out)
	}
}
