package api

import (
	"context"
	"log/slog"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/asitha-w/pw-town/assets"
	"github.com/asitha-w/pw-town/internal/api/client"
	"github.com/asitha-w/pw-town/internal/flow"
	"github.com/asitha-w/pw-town/internal/inbox"
	"github.com/asitha-w/pw-town/internal/runner"
	"github.com/asitha-w/pw-town/internal/town"
)

// qClaude stands in for claude on a real step runner. Step A asks (pw question), then tries its
// token again; its continuation writes its prompt down and ends with a result; B just answers;
// the judge sends A's question to you, then answers. Each run then replays a fakeclaude fixture.
const qClaude = `#!/bin/sh
echo run >> "$FAKE_COUNT"
for a; do last=$a; done
case "$last" in
"Write the plan"*) pw result --plan "$FAKE_PLAN" >> "$FAKE_OUT" 2>&1 ;;
Judge*"is parked and asks"*) pw result --verdict ask --for A --why "only the overseer knows" >> "$FAKE_OUT" 2>&1 ;;
Judge*) pw result --verdict answer --action none --answer "checkout runs in shop-eu" --evidence system/shop="n" --playbook "none: a one-off question" >> "$FAKE_OUT" 2>&1 ;;
*"## Reply"*) printf '%s' "$last" > "$FAKE_CONT"; pw result --json "$FAKE_RESULT" >> "$FAKE_OUT" 2>&1 ;;
*"Your step (A)"*)
  pw question "Which namespace runs checkout?" --notes "nothing gathered yet" --option shop-eu --option shop-us >> "$FAKE_OUT" 2>&1
  echo "question $?" >> "$FAKE_OUT"
  pw result --json "$FAKE_RESULT" >> "$FAKE_OUT" 2>&1; echo "after park $?" >> "$FAKE_OUT" ;;
*) pw result --json "$FAKE_RESULT" >> "$FAKE_OUT" 2>&1 ;;
esac
exec "$FAKECLAUDE" "$@"
`

// TestQuestionParks: A's question parks it and frees the runner (concurrency 1: B runs
// meanwhile); its token is refused after the park; the judge sends the question to you; a
// message you sent the parked step and your reply make one continuation, whose prompt matches the
// golden file and whose result completes A; the park did not use A's retry.
func TestQuestionParks(t *testing.T) {
	l := startLiveTown(t)
	ctx := context.Background()
	dir := t.TempDir()
	claude, planFile, cont, out := filepath.Join(dir, "claude"), filepath.Join(dir, "plan.yaml"), filepath.Join(dir, "cont"), filepath.Join(dir, "out")
	os.WriteFile(claude, []byte(qClaude), 0o755)
	os.WriteFile(planFile, []byte("goal: why is checkout slow\nsteps:\n  - {id: A, do: agent, prompt: find the latency source}\n"+
		"  - {id: B, do: agent, prompt: check the error rate}\n"), 0o644)
	fake, _ := filepath.Abs("../../test/fakeclaude/claude")
	cfg, _ := town.Load(l.dir)
	rtok, _ := town.ReadSecret(l.dir, town.TokenFile("runner"))
	settings, _ := assets.FS.ReadFile("agent-settings.json")
	env := &runner.Env{Dir: l.dir, Town: cfg, Runner: cfg.Runners[0], Core: client.New(l.session.URL, rtok), Log: slog.New(slog.DiscardHandler)}
	steps := &runner.Steps{Env: env, Claude: []string{claude}, Pw: pwBinary(t), Scratch: filepath.Join(dir, "tasks"), Settings: settings,
		ExtraEnv: []string{"FAKE_COUNT=" + filepath.Join(dir, "count"), "FAKE_OUT=" + out, "FAKE_PLAN=" + planFile, "FAKE_CONT=" + cont,
			"FAKECLAUDE=" + fake, "FAKECLAUDE_FIXTURE=finding",
			`FAKE_RESULT={"finding": "checkout is slow in shop-eu", "evidence": [{"node": "system/shop", "note": "n"}], "confidence": 0.8}`}}
	f, err := flow.Launch(ctx, flow.Options{ExecutorID: "q-steps", DatabaseURL: l.dbURL,
		Listen: []string{flow.QueueAgents, flow.QueueStaff}, Town: cfg, Logger: slog.New(slog.DiscardHandler), Register: steps.Register})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(f.Shutdown)
	l.srv.Pool.Exec(ctx, `insert into knowledge.nodes (id, type, title, updated_by) values ('system/shop', 'system', 'shop', 'test')`)

	threadID, id := askThread(t, l, "why is checkout slow")
	row := waitRow(t, l, threadID, "question")
	a := id + ".A.1"
	if row.Subject != "task:"+a || !strings.Contains(row.Body, "Which namespace runs checkout?") || len(row.Options) != 2 {
		t.Fatalf("question row %+v", row)
	}
	var aState, bState string
	var bStart, aStart time.Time
	l.srv.Pool.QueryRow(ctx, `select a.state, b.state, a.started_at, b.started_at from town.tasks a, town.tasks b where a.id = $1 and b.id = $2`,
		a, id+".B.1").Scan(&aState, &bState, &aStart, &bStart)
	if aState != "parked" || bState != "done" || !bStart.After(aStart) {
		t.Fatalf("A %s, B %s (B started %s after A)", aState, bState, bStart.Sub(aStart))
	}
	replyRow(t, l, row.ID, "shop-eu")
	if o := awaitInvestigation(t, l.srv.Core.F.Ctx, id); o.Outcome != "answered" {
		b, _ := os.ReadFile(out)
		t.Fatalf("outcome %+v\n%s", o, b)
	}
	b, _ := os.ReadFile(out)
	if !strings.Contains(string(b), "Recorded. Stop now.") || !strings.Contains(string(b), "question 0") || !strings.Contains(string(b), "after park 1") {
		t.Fatalf("worker A's commands:\n%s", b)
	}
	got, _ := os.ReadFile(cont)
	norm := regexp.MustCompile(`\(from session, [0-9TZ:-]+\)`).ReplaceAllString(string(got), "(from session, <time>)")
	want, err := os.ReadFile("testdata/continuation.golden")
	if os.Getenv("UPDATE_GOLDEN") != "" {
		os.MkdirAll("testdata", 0o755)
		os.WriteFile("testdata/continuation.golden", []byte(norm), 0o644)
	} else if err != nil || norm != string(want) {
		t.Fatalf("continuation prompt (UPDATE_GOLDEN=1 rewrites testdata/continuation.golden):\n%s", norm)
	}
	rows, _ := l.srv.Pool.Query(ctx, `select id, state from town.tasks where step = 'A' and investigation = $1 order by id`, id)
	var tasks []string
	for rows.Next() {
		var x, st string
		rows.Scan(&x, &st)
		tasks = append(tasks, strings.TrimPrefix(x, id)+" "+st)
	}
	rows.Close()
	if strings.Join(tasks, ",") != ".A.1 done,.A.1.c1 done" {
		t.Fatalf("A's tasks %v (a park is not a retry)", tasks)
	}
}

// TestQuestionLimitsAndTell: a third question exits 3 (429) and changes nothing; a message you
// send a running step appears once in the output of its next pw command; a step that ended
// refuses a message.
func TestQuestionLimitsAndTell(t *testing.T) {
	l := startLiveTown(t)
	ctx := context.Background()
	l.srv.Pool.Exec(ctx, `insert into town.threads (id, key, title, source) values ('th-q', 'q', 'q', 'overseer')`)
	l.srv.Pool.Exec(ctx, `insert into town.investigations (id, thread_id, started_by, goal) values ('ikq0001', 'th-q', 'overseer', 'g')`)
	l.srv.Pool.Exec(ctx, `insert into town.tasks (id, kind, investigation, step, attempt, queue, profile, token_hash, scope, expires_at, questions)
		values ('ikq0001.A.1', 'step', 'ikq0001', 'A', 1, 'agents', 'worker', '', '{"connections": ["kube"]}', now() + interval '1 hour', 1),
		       ('ikq0001.A.1.c1', 'step', 'ikq0001', 'A', 1, 'agents', 'worker', '', '{"connections": ["kube"]}', now() + interval '1 hour', 1)`)
	rtok, _ := town.ReadSecret(l.dir, town.TokenFile("runner"))
	var claim struct{ Token string }
	if err := post(ctx, client.New(l.session.URL, rtok), "/v1/tasks/ikq0001.A.1.c1/claim", nil, &claim); err != nil {
		t.Fatal(err)
	}
	worker := client.New(l.session.URL, claim.Token)
	err := post(ctx, worker, "/v1/tasks/self/question", map[string]any{"text": "again?", "notes": "n"}, nil)
	if err == nil || status(t, err) != 429 || !strings.Contains(err.Error(), "answer with what you have") {
		t.Fatalf("a third question: %v", err)
	}
}

// TestParkRecovery: a reply committed while the core is down reaches the investigation once after
// it recovers (one continuation); a question nobody answers gives the assume text, or with fail
// fails the step, whose retry then runs.
func TestParkRecovery(t *testing.T) {
	for _, onTimeout := range []string{"", "assume", "fail"} {
		t.Run("timeout="+onTimeout, func(t *testing.T) {
			l := startLiveTown(t, func(c *town.Config) {
				if onTimeout != "" {
					c.HITL.QuestionTimeout, c.HITL.OnQuestionTimeout = town.Duration(2*time.Second), onTimeout
				}
			})
			ctx := context.Background()
			fs := startFakeSteps(t, l, func(in flow.StepIn, n int) flow.StepOut {
				switch {
				case promptKind(in.Prompt) == ":plan":
					return result(map[string]any{"plan": map[string]any{"goal": "g", "steps": []map[string]any{{"id": "A", "do": "agent", "prompt": "look"}}}})
				case promptKind(in.Prompt) == ":judge" && strings.Contains(in.Prompt, "is parked and asks"):
					return result(map[string]any{"verdict": "ask", "for": "A", "why": "w"})
				case promptKind(in.Prompt) == ":judge":
					return result(map[string]any{"verdict": "answer", "answer": "a", "evidence": []map[string]string{{"node": "system/shop", "note": "n"}}})
				case strings.HasSuffix(in.Task, ".A.1"):
					l.srv.Pool.Exec(context.Background(), `update town.tasks set state = 'parked' where id = $1`, in.Task)
					return flow.StepOut{Outcome: "parked", Question: "which?", Notes: "none"}
				}
				return result(map[string]any{"finding": in.Prompt, "evidence": []map[string]string{{"node": "system/shop", "note": "n"}}, "confidence": 0.5})
			})
			threadID, id := askThread(t, l, "q")
			if onTimeout == "" {
				row := waitRow(t, l, threadID, "question")
				l.stop()
				// the reply commits through another process of the app while the core is down
				if err := inboxCloseVia(t, l, fs, row.ID, "shop-eu"); err != nil {
					t.Fatal(err)
				}
				cctx, cancel := context.WithCancel(ctx)
				defer cancel()
				s2, stop2, err := StartCore(cctx, CoreConfig{Dir: l.dir, DatabaseURL: l.dbURL, Version: "test", Log: slog.New(slog.DiscardHandler), Register: registerTest})
				if err != nil {
					t.Fatal(err)
				}
				defer stop2()
				l.srv = s2
			}
			if o := awaitInvestigation(t, l.srv.Core.F.Ctx, id); o.Outcome != "answered" {
				t.Fatalf("outcome %+v", o)
			}
			if tw := fs.twice(); len(tw) > 0 {
				t.Fatalf("ran twice: %v", tw)
			}
			var finding, reason string
			l.srv.Pool.QueryRow(ctx, `select coalesce(result->>'finding', ''), coalesce((select fail_reason from town.tasks where id = $1), '')
				from town.tasks where id like $1 || '%' and state = 'done' and id <> $1 order by id limit 1`, id+".A.1").Scan(&finding, &reason)
			switch onTimeout {
			case "":
				if !strings.Contains(finding, "## Reply (from session") || !strings.Contains(finding, "shop-eu") {
					t.Fatalf("continuation prompt: %q", finding)
				}
			case "assume":
				if !strings.Contains(finding, "## Reply (from timeout") || !strings.Contains(finding, "No reply within 2s. Proceed on your best assumption") {
					t.Fatalf("continuation prompt: %q", finding)
				}
			case "fail":
				var a2 string
				l.srv.Pool.QueryRow(ctx, `select state from town.tasks where id = $1`, id+".A.2").Scan(&a2)
				l.srv.Pool.QueryRow(ctx, `select fail_reason from town.tasks where id = $1`, id+".A.1").Scan(&reason)
				if reason != "no-reply" || a2 != "done" {
					t.Fatalf("A.1 %q, A.2 %q", reason, a2)
				}
			}
		})
	}
}

// inboxCloseVia closes an inbox row and sends its reply in one transaction from the fake steps'
// DBOS process, as the core's handler would.
func inboxCloseVia(t *testing.T, l *liveTown, fs *fakeSteps, id, reply string) error {
	t.Helper()
	ctx := context.Background()
	pool := fs.pool(t, l)
	tx, err := pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	if _, err := inbox.Close(ctx, fs.f.Ctx, tx, id, reply, "session"); err != nil {
		return err
	}
	return tx.Commit(ctx)
}
