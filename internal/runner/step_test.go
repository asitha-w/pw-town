package runner

import (
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/asitha-w/pw-town/internal/api/client"
	"github.com/asitha-w/pw-town/internal/flow"
	"github.com/asitha-w/pw-town/internal/town"
)

// longClaude prints a result line with the given cost, then runs on (a child holds its stdout, as
// a Bash command of claude's would) until it is killed.
const longClaude = `#!/bin/sh
echo '{"type":"result","subtype":"success","total_cost_usd":'"$COST"',"usage":{"input_tokens":1,"output_tokens":1}}'
sleep 30
`

// fakeCore answers what a step's run asks: claim, progress (with the run's state), usage and the
// transcript.
func fakeCore(t *testing.T, state *atomic.Value) *client.Client {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasSuffix(r.URL.Path, "/claim"):
			json.NewEncoder(w).Encode(map[string]string{"token": "pwt_x"})
		case strings.HasSuffix(r.URL.Path, "/progress"):
			st := state.Load().(string)
			json.NewEncoder(w).Encode(map[string]string{"state": st, "fail_reason": map[string]string{"failed": "cancelled"}[st]})
		default:
			w.WriteHeader(http.StatusNoContent)
		}
	}))
	t.Cleanup(srv.Close)
	return client.New(srv.URL, "runner")
}

// TestStepKilled: a run whose stream reports a cost over its cap is stopped, and so is a run
// whose run the core has ended (pw stop); each within seconds, through the wrapper that would
// run as uid agent in the image, with its child processes.
func TestStepKilled(t *testing.T) {
	old := ProgressEvery
	ProgressEvery = 100 * time.Millisecond
	t.Cleanup(func() { ProgressEvery = old })
	dir := t.TempDir()
	claude := filepath.Join(dir, "claude")
	os.WriteFile(claude, []byte(longClaude), 0o755)
	for _, c := range []struct {
		name, cost, state, want string
	}{
		{"over the run cap", "2.5", "running", "spend-limit"},
		{"stopped by the core", "0.01", "failed", "cancelled"},
	} {
		t.Run(c.name, func(t *testing.T) {
			var st atomic.Value
			st.Store(c.state)
			env := &Env{Dir: dir, Town: &town.Config{}, Core: fakeCore(t, &st), Log: slog.New(slog.DiscardHandler)}
			s := &Steps{Env: env, Claude: []string{claude}, Pw: "/usr/bin/true", Scratch: filepath.Join(dir, "runs"),
				ExtraEnv: []string{"COST=" + c.cost}}
			start := time.Now()
			got := s.run(context.Background(), flow.StepIn{Run: "work_a1.A.1", Kind: "worker", Prompt: "p",
				Settings: town.Agent{Model: "haiku", MaxTurns: 5, MaxUSD: 1}})
			if got != c.want || time.Since(start) > 10*time.Second {
				t.Fatalf("reason %q after %s, want %q within 10s", got, time.Since(start), c.want)
			}
		})
	}
}

// TestStepSettingsUnwritable: when the guard hook's settings file cannot be written the
// step fails and claude never starts (it would run with a --settings path that does not exist).
func TestStepSettingsUnwritable(t *testing.T) {
	dir := t.TempDir()
	claude, ran := filepath.Join(dir, "claude"), filepath.Join(dir, "ran")
	os.WriteFile(claude, []byte("#!/bin/sh\ntouch "+ran+"\n"), 0o755)
	os.MkdirAll(filepath.Join(dir, "runs", "work_a1.A.2", "settings.json"), 0o755) // a folder where the file goes
	var st atomic.Value
	st.Store("running")
	env := &Env{Dir: dir, Town: &town.Config{}, Core: fakeCore(t, &st), Log: slog.New(slog.DiscardHandler)}
	s := &Steps{Env: env, Claude: []string{claude}, Pw: "/usr/bin/true", Scratch: filepath.Join(dir, "runs")}
	got := s.run(context.Background(), flow.StepIn{Run: "work_a1.A.2", Kind: "worker", Prompt: "p",
		Settings: town.Agent{Model: "haiku", MaxTurns: 5, MaxUSD: 1}})
	if !strings.Contains(got, "settings") {
		t.Errorf("reason %q, want the settings failure", got)
	}
	if _, err := os.Stat(ran); err == nil {
		t.Error("claude ran without its guard hook's settings")
	}
}

// A worker on the overseer's machine gets a shell: every tool, the town's keys where each tool
// looks for its login, and the keys' never lists for its hook. A Mayor keeps Bash running pw only.
func TestStepShell(t *testing.T) {
	dir := t.TempDir()
	claude, argsF := filepath.Join(dir, "claude"), filepath.Join(dir, "args")
	os.WriteFile(claude, []byte("#!/bin/sh\necho \"$@\" > "+argsF+".$PW_KIND_T\nenv >> "+argsF+".$PW_KIND_T\n"), 0o755)
	var st atomic.Value
	st.Store("running")
	InContainer = func() bool { return false }
	c := &town.Config{Connections: map[string]town.Connection{"kube-dev": {Tool: "kubectl", Context: "dev"}, "gh": {Tool: "gh"}}}
	env := &Env{Dir: dir, Town: c, Core: fakeCore(t, &st), Log: slog.New(slog.DiscardHandler)}
	for _, kind := range []string{"worker", "mayor"} {
		s := &Steps{Env: env, Claude: []string{claude}, Pw: "/usr/bin/true", Scratch: filepath.Join(dir, "runs"), ExtraEnv: []string{"PW_KIND_T=" + kind}}
		s.run(context.Background(), flow.StepIn{Run: "work_a1." + kind, Kind: kind, Prompt: "p", Settings: town.Agent{Model: "haiku", MaxTurns: 5, MaxUSD: 1}})
	}
	w, _ := os.ReadFile(argsF + ".worker")
	for _, want := range []string{"--allowedTools Bash,Read,Edit,Write,Glob,Grep", "KUBECONFIG=" + filepath.Join(dir, town.ConnectionDir("kube-dev"), "kubeconfig"),
		"GH_CONFIG_DIR=", "GIT_CONFIG_VALUE_1=!gh auth git-credential", `"gh pr merge"`, `"kubectl delete @dev"`, "HOME=" + os.Getenv("HOME") + "\n", "CLAUDE_CONFIG_DIR="} {
		if !strings.Contains(string(w), want) {
			t.Errorf("worker: no %s in\n%s", want, w)
		}
	}
	m, _ := os.ReadFile(argsF + ".mayor")
	if !strings.Contains(string(m), "--allowedTools Bash(pw *)") || strings.Contains(string(m), "PW_NEVER") || strings.Contains(string(m), "KUBECONFIG") {
		t.Errorf("mayor:\n%s", m)
	}
}

// TestProgressTools: a run's tool calls are counted by tool from its stream, as recorded.
func TestProgressTools(t *testing.T) {
	b, err := os.ReadFile("../../test/fakeclaude/fixtures/finding.jsonl")
	if err != nil {
		t.Fatal(err)
	}
	p := &progress{}
	p.Write(b)
	if got := p.toolCounts(); len(got) != 1 || got["Bash"] != 11 || p.turns != 11 {
		t.Fatalf("tools %v, turns %d", got, p.turns)
	}
}
