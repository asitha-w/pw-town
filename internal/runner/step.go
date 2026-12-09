package runner

// The agent workflow: one claude -p run for a plan step or a Mayor turn.

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/dbos-inc/dbos-transact-golang/dbos"

	"github.com/asitha-w/pw-town/internal/flow"
	"github.com/asitha-w/pw-town/internal/runes"
	"github.com/asitha-w/pw-town/internal/town"
)

// Steps runs plan steps and Mayor turns for a runner serving agents queues.
type Steps struct {
	Env     *Env
	Claude  []string          // the claude command (argv prefix); tests use fakeclaude
	Pw      string            // the pw binary the agent runs
	Scratch string            // task folders; default /var/lib/pw/tasks in a container, else a temp dir
	Skills  map[string]string // a step's kind (worker, mayor) → skill text, appended to the system prompt
	// Settings is the --settings file's content: the pw guard-bash PreToolUse hook.
	Settings []byte
	ExtraEnv []string // tests: fakeclaude's switches
}

// MaxRun bounds one claude process; a step past it is killed and fails.
var MaxRun = 60 * time.Minute

// Register registers the agent workflow. A recovery re-runs a paid Claude run, so it
// is recovered at most twice (DBOS's default is 100); past that it is MAX_RECOVERY_ATTEMPTS_EXCEEDED.
func (s *Steps) Register(ctx dbos.Context) {
	dbos.RegisterWorkflow(ctx, s.step, dbos.WithWorkflowName(flow.WfAgent), dbos.WithMaxRecoveryAttempts(2))
}

// ServesAgents reports whether a runner serves any agents queue.
func ServesAgents(r town.Runner) bool {
	return slices.ContainsFunc(r.Serves, func(q string) bool { return q == flow.QueueAgents || strings.HasPrefix(q, flow.AgentsPrefix) })
}

// step runs claude once, then reads the outcome the core sent at pw result (10 s: the one Recv
// allowed outside flow/wait.go). Nothing there is a failure with the run's reason.
func (s *Steps) step(ctx dbos.Context, in flow.StepIn) (flow.StepOut, error) {
	reason, err := dbos.RunAsStep(ctx, func(sctx context.Context) (string, error) { return s.run(sctx, in), nil }, dbos.WithStepName("run"))
	if err != nil {
		return flow.StepOut{}, err
	}
	out, err := dbos.Recv[flow.StepOut](ctx, flow.MsgOutcome, 10*time.Second)
	if errors.Is(err, dbos.ErrTimeout) {
		return flow.StepOut{Outcome: "failed", Reason: reason}, nil
	}
	return out, err
}

// run is one worker step or Mayor turn. A Mayor, and a worker in a container, has Bash running pw
// only. A worker on the overseer's machine has the overseer's shell: every tool, the town's connections
// in its environment, and a hook that stops what a connection's never list names and records the rest.
// It returns the failure reason to use when no result came.
func (s *Steps) run(ctx context.Context, in flow.StepIn) string {
	set := in.Settings
	tools, allowed, env := "Bash", "Bash(pw *)", []string(nil)
	if in.Kind == "worker" && !InContainer() {
		tools, allowed = "Bash,Read,Edit,Write,Glob,Grep", "Bash,Read,Edit,Write,Glob,Grep"
		env = append(ShellEnv(s.Env.Dir, s.Env.Town), "PATH="+filepath.Dir(s.Pw)+":"+os.Getenv("PATH"))
	}
	reason, _ := s.claude(ctx, in.Task, in.Prompt, set.Model, set.MaxUSD, env, func(dir string) []string {
		settings := filepath.Join(dir, "settings.json")
		if os.WriteFile(settings, s.Settings, 0o644) != nil {
			return nil // claude never starts without its guard hook
		}
		args := []string{"--tools", tools, "--allowedTools", allowed, "--setting-sources", "", "--strict-mcp-config",
			"--no-session-persistence", "--settings", settings}
		if sk := s.Skills[in.Kind]; sk != "" {
			args = append(args, "--append-system-prompt", sk)
		}
		return append(args, "--max-turns", fmt.Sprint(set.MaxTurns))
	})
	return reason
}

// ShellEnv is what a worker with the overseer's shell gets on top of a bare environment: the
// overseer's PATH and HOME, each connection's login where its tool looks for it (so a command reaches a
// system as the town's connection, never as whatever the overseer is logged in to), git pushing with the
// gh connection, and the connections' never lists for the hook.
func ShellEnv(dir string, c *town.Config) []string {
	env := BaseEnv()
	var kube, never []string
	for name, cn := range c.Connections {
		base := filepath.Join(dir, town.ConnectionDir(name))
		switch cn.Tool {
		case "kubectl":
			kube = append(kube, filepath.Join(base, "kubeconfig"))
		case "az":
			env = append(env, "AZURE_CONFIG_DIR="+filepath.Join(base, "azure"))
		case "gh":
			env = append(env, "GH_CONFIG_DIR="+filepath.Join(base, "gh"), "GH_PROMPT_DISABLED=1", "GIT_TERMINAL_PROMPT=0", "GIT_CONFIG_COUNT=2",
				"GIT_CONFIG_KEY_0=credential.https://github.com.helper", "GIT_CONFIG_VALUE_0=",
				"GIT_CONFIG_KEY_1=credential.https://github.com.helper", "GIT_CONFIG_VALUE_1=!gh auth git-credential")
		case "gcx":
			env = append(env, "GCX_CONFIG="+filepath.Join(base, town.ConnectionFile("gcx")))
		}
		_, n := cn.Terms()
		for _, e := range n {
			if cn.Context != "" { // one context's list does not stop the same tool on another
				e += " @" + cn.Context
			}
			never = append(never, e)
		}
	}
	slices.Sort(kube)
	slices.Sort(never)
	nj, _ := json.Marshal(slices.Compact(never))
	return append(env, "KUBECONFIG="+strings.Join(kube, ":"), "NO_COLOR=1", "PW_NEVER="+string(nj))
}

// claude claims the task's token, runs claude in a task folder with the flags given, posts
// progress and usage, uploads the transcript and removes the folder. It returns the failure
// reason to use when no result came, and the run's last result line.
func (s *Steps) claude(ctx context.Context, task, prompt, model string, maxUSD float64, env []string, flags func(dir string) []string) (string, runResult) {
	core := s.Env.Core
	var claim struct {
		Token string `json:"token"`
	}
	if _, err := core.Do(ctx, "POST", "/v1/tasks/"+task+"/claim", nil, &claim); err != nil {
		return "claim: " + err.Error(), runResult{}
	}
	root := s.Scratch
	if root == "" {
		root = filepath.Join(os.TempDir(), "pw-tasks")
		if InContainer() {
			root = "/var/lib/pw/tasks"
		}
	}
	dir := filepath.Join(root, task)
	defer os.RemoveAll(dir)
	home := filepath.Join(dir, "home")
	if err := os.MkdirAll(home, 0o755); err != nil {
		return "task folder: " + err.Error(), runResult{}
	}
	os.Chmod(dir, 0o755)
	os.Chmod(home, 0o777) // claude (uid agent) writes its state here; nothing else is writable to it
	args := append(slices.Clone(s.Claude), "-p", "--output-format", "stream-json", "--verbose")
	fl := flags(dir)
	if fl == nil {
		return "task folder: its settings could not be written", runResult{}
	}
	args = append(append(args, fl...), "--model", model, "--max-budget-usd", fmt.Sprintf("%.2f", maxUSD), "--", prompt)

	tok, _ := town.ReadSecret(s.Env.Dir, town.SecretClaude)
	cctx, cancel := context.WithTimeout(ctx, MaxRun+10*time.Second)
	defer cancel()
	stopFile := filepath.Join(dir, "stop")
	wrapped := append([]string{"-c", agentWrap, "pw-agent", stopFile, fmt.Sprint(int(MaxRun.Seconds()))}, args...)
	cmd := exec.CommandContext(cctx, "sh", wrapped...)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true} // on the host the runner may kill the group itself
	cmd.Cancel = func() error { return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) }
	cmd.WaitDelay = 5 * time.Second
	cmd.Dir = dir
	cmd.Env = []string{"PATH=" + filepath.Dir(s.Pw) + ":/usr/local/bin:/usr/bin:/bin", "HOME=" + home, "LANG=C.UTF-8", "TERM=dumb",
		"DISABLE_AUTOUPDATER=1", "CLAUDE_CODE_DISABLE_BACKGROUND_TASKS=1", "PW_CORE_URL=" + core.URL, "PW_TOKEN=" + claim.Token,
		"CLAUDE_CODE_OAUTH_TOKEN=" + strings.TrimSpace(tok)}
	if env != nil { // the overseer's HOME; claude's own state stays in the task folder
		env = append(env, "CLAUDE_CONFIG_DIR="+filepath.Join(home, ".claude"))
	}
	cmd.Env = append(append(cmd.Env, env...), s.ExtraEnv...)
	streamF, err1 := os.Create(filepath.Join(dir, "stream.jsonl"))
	stderrF, err2 := os.Create(filepath.Join(dir, "stderr"))
	if err := errors.Join(err1, err2); err != nil {
		return "task folder: " + err.Error(), runResult{}
	}
	prog := &progress{}
	cmd.Stdout, cmd.Stderr = io.MultiWriter(streamF, prog), stderrF
	if InContainer() {
		AsAgent(cmd)
	}
	done, why := make(chan struct{}), make(chan string, 1)
	// why: the runner stopped the run, because the core ended the task or its cost passed the cap
	stop := func() { os.WriteFile(stopFile, nil, 0o644) }
	go func() { why <- s.postProgress(ctx, task, prog, maxUSD, done, stop) }()
	started := time.Now()
	runErr := cmd.Run()
	close(done)
	killed := <-why
	if killed == "" && time.Since(started) >= MaxRun {
		killed = "timed-out"
	}
	streamF.Close()
	stderrF.Close()

	res := prog.last()
	if res.Model == "" {
		res.Model = model
	}
	if _, err := core.Do(ctx, "POST", "/v1/tasks/"+task+"/usage", map[string]any{"model": res.Model, "cost_usd": res.Cost,
		"tokens_in": res.In, "tokens_out": res.Out, "tools": prog.toolCounts()}, nil); err != nil {
		s.Env.Log.Warn("usage", "task", task, "err", err)
	}
	s.upload(ctx, task, dir)
	if killed != "" {
		return killed, res
	}
	return failReason(res, runErr, cctx.Err()), res
}

// agentWrap runs claude (as uid agent in the image) in its own session and kills that whole
// process group when the runner creates the stop file (pw stop, the run's cost cap) or after
// MaxRun: in the image the runner cannot signal uid agent (no CAP_KILL), so the wrapper, running
// as agent beside claude, does it. Arguments: the stop file, MaxRun in seconds, the command.
const agentWrap = `stop=$1 end=$(( $(date +%s) + $2 )); shift 2
if command -v setsid >/dev/null 2>&1; then setsid "$@" & else "$@" & fi
pid=$!
( while [ ! -e "$stop" ] && [ "$(date +%s)" -lt "$end" ]; do sleep 1; done
  kill -KILL -$pid 2>/dev/null || kill -KILL $pid ) >/dev/null 2>&1 &
w=$!
wait $pid; rc=$?
kill $w 2>/dev/null
exit $rc`

// failReason is the tasks.fail_reason of a run that ended without a result.
func failReason(r runResult, runErr, timeout error) string {
	switch {
	case timeout != nil:
		return "timed-out"
	case r.Subtype == "error_max_turns":
		return "turns"
	case r.Subtype == "error_max_budget_usd":
		return "spend-limit"
	case strings.Contains(r.Text, "authentication") || strings.Contains(r.Text, "OAuth"):
		return "claude-auth"
	case strings.Contains(r.Text, "usage limit") || strings.Contains(r.Text, "rate limit"):
		return "claude-limited"
	case runErr != nil && r.Subtype == "":
		return "claude: " + runErr.Error()
	}
	return "no-result"
}

// ProgressEvery is how often a run posts its progress and learns whether its task still runs.
var ProgressEvery = 5 * time.Second

// postProgress posts {turns, cost_usd, last, at} every 5 s while the run lives ({} when nothing
// changed: no write). It stops the run (kill) when the core says the task has ended (pw stop
// cancelled it) or when a result line's cost passed the run's cap, and says why.
func (s *Steps) postProgress(ctx context.Context, task string, p *progress, maxUSD float64, done <-chan struct{}, kill func()) string {
	t := time.NewTicker(ProgressEvery)
	defer t.Stop()
	var sent string
	for {
		select {
		case <-done:
			return ""
		case <-t.C:
			if c := p.last().Cost; maxUSD > 0 && c > maxUSD {
				kill()
				return "spend-limit"
			}
			body := p.snapshot()
			b, _ := json.Marshal(map[string]any{"turns": body["turns"], "cost_usd": body["cost_usd"], "last": body["last"]})
			if string(b) == sent {
				body = map[string]any{}
			}
			var st struct {
				State  string `json:"state"`
				Reason string `json:"fail_reason"`
			}
			if _, err := s.Env.Core.Do(ctx, "POST", "/v1/tasks/"+task+"/progress", body, &st); err == nil {
				sent = string(b)
				if st.State == "failed" {
					kill()
					return st.Reason
				}
			}
		}
	}
}

// maxTranscript cuts the stream before upload.
const maxTranscript = 20 << 20

// upload sends the stream and stderr, gzipped, three tries each; the step's result never waits
// for it to succeed.
func (s *Steps) upload(ctx context.Context, task, dir string) {
	for _, f := range []string{"stream", "stderr"} {
		name := map[string]string{"stream": "stream.jsonl", "stderr": "stderr"}[f]
		var raw []byte
		if fh, err := os.Open(filepath.Join(dir, name)); err == nil {
			raw, _ = io.ReadAll(io.LimitReader(fh, maxTranscript+1)) // never more than the cut in memory
			fh.Close()
		}
		if len(raw) > maxTranscript {
			raw = append(raw[:maxTranscript], []byte("\n{\"type\":\"pw\",\"note\":\"transcript cut at 20 MB\"}\n")...)
		}
		var gz bytes.Buffer
		zw := gzip.NewWriter(&gz)
		zw.Write(raw)
		zw.Close()
		for try := range 3 {
			err := s.Env.Core.Put(ctx, "/v1/tasks/"+task+"/transcript?file="+f, "application/gzip", gz.Bytes())
			if err == nil {
				break
			}
			s.Env.Log.Warn("transcript upload", "task", task, "file", f, "try", try+1, "err", err)
			if try < 2 {
				time.Sleep(time.Duration(try+1) * time.Second)
			}
		}
	}
}

// runResult is what claude's last result line says.
type runResult struct {
	Subtype, Text, Model string
	Cost                 float64
	In, Out              int64
}

// progress reads claude's stream-json as it is written: tool calls (and how many of each tool), the
// last Bash command, and the last result line (the last one is the run's total).
type progress struct {
	mu    sync.Mutex
	buf   []byte
	turns int
	tools map[string]int
	cmd   string
	res   runResult
}

func (p *progress) Write(b []byte) (int, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.buf = append(p.buf, b...)
	for {
		i := bytes.IndexByte(p.buf, '\n')
		if i < 0 {
			break
		}
		p.line(p.buf[:i])
		p.buf = p.buf[i+1:]
	}
	// One line past the transcript's cut is dropped; up to it a line is kept whole, since the last
	// result line, which carries the run's cost, can be long (its text is the worker's answer).
	if len(p.buf) > maxTranscript {
		p.buf = p.buf[:0]
	}
	return len(b), nil
}

func (p *progress) line(l []byte) {
	var x struct {
		Type    string  `json:"type"`
		Subtype string  `json:"subtype"`
		Result  string  `json:"result"`
		Cost    float64 `json:"total_cost_usd"`
		Usage   struct {
			In    int64 `json:"input_tokens"`
			Out   int64 `json:"output_tokens"`
			Cache int64 `json:"cache_read_input_tokens"`
		} `json:"usage"`
		ModelUsage map[string]json.RawMessage `json:"modelUsage"`
		Message    struct {
			Content []struct {
				Type  string `json:"type"`
				Name  string `json:"name"`
				Input struct {
					Command string `json:"command"`
				} `json:"input"`
			} `json:"content"`
		} `json:"message"`
	}
	if json.Unmarshal(l, &x) != nil {
		return
	}
	switch x.Type {
	case "assistant":
		for _, c := range x.Message.Content {
			if c.Type == "tool_use" {
				p.turns++
				if p.tools == nil {
					p.tools = map[string]int{}
				}
				p.tools[c.Name]++
				if c.Name == "Bash" {
					p.cmd = runes.Cut(strings.TrimSpace(c.Input.Command), 80, "")
				}
			}
		}
	case "result":
		p.res = runResult{Subtype: x.Subtype, Text: x.Result, Cost: x.Cost, In: x.Usage.In + x.Usage.Cache, Out: x.Usage.Out}
		for m := range x.ModelUsage {
			p.res.Model = m
		}
	}
}

func (p *progress) snapshot() map[string]any {
	p.mu.Lock()
	defer p.mu.Unlock()
	return map[string]any{"turns": p.turns, "cost_usd": p.res.Cost, "last": p.cmd, "at": time.Now().UTC()}
}

// toolCounts is how many times the run called each tool, by the tool's name.
func (p *progress) toolCounts() map[string]int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return maps.Clone(p.tools)
}

func (p *progress) last() runResult {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.res
}
