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
	Scratch string            // run folders; default /var/lib/pw/runs in a container, else a temp dir
	Work    string            // workers' work folders; default /town-rw/work (.pw/work) in a container, else a temp dir
	Skills  map[string]string // a step's kind (worker, mayor) → skill text, appended to the system prompt
	// Settings is the --settings file's content: the pw guard-bash PreToolUse hook.
	Settings []byte
	ExtraEnv []string // tests: fakeclaude's switches
	one      sync.Mutex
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

// run is one worker step or Mayor turn, in a container. Both hold no login: a Mayor has Bash running
// pw only; a worker also has git for local work and the file tools in its work folder, the run's
// own folder of .pw/work, which the local runner sees too. Everything that reaches a system goes
// through pw x, the broker. It returns the failure reason to use when no result came.
//
// A docker runner runs one at a time, whatever queues it serves: every run is uid agent, which could
// read another's token in /proc (count: instances run side by side, each its own container). Before
// and after, every process and temporary file of uid agent goes; a run that waited gets what is
// left of its deadline (flow.StepDeadline).
func (s *Steps) run(ctx context.Context, in flow.StepIn) string {
	limit := MaxRun
	if s.Env.Runner.Where == "docker" {
		queued := time.Now()
		s.one.Lock()
		defer s.one.Unlock()
		sweep()
		defer sweep()
		if limit = min(MaxRun, flow.StepDeadline-time.Since(queued)-10*time.Minute); limit < time.Minute {
			return "deadline: it waited for the run before it on its runner"
		}
	}
	token, err := s.Env.Claim(ctx, in.Run)
	if err != nil {
		return "claim: " + err.Error()
	}
	set := in.Settings
	tools, allowed, work := "Bash", "Bash(pw *)", ""
	if in.Kind == "worker" || in.Kind == "citizen" { // a citizen works as a worker does, the whole job
		tools, allowed = "Bash,Read,Edit,Write,Glob,Grep", "Bash(pw *),Bash(git *),Read,Edit,Write,Glob,Grep"
		root := s.Work
		if root == "" {
			root = filepath.Join(os.TempDir(), "pw-work")
			if InContainer() {
				root = "/town-rw/work"
			}
		}
		if work, err = fresh(root, town.RunFolder(in.Run, token, "work")); err != nil {
			return "work folder: " + err.Error()
		}
		os.Chmod(work, 0o777) // the agent (uid agent) writes here, the local runner (the overseer) too
		defer os.RemoveAll(work)
	}
	reason, _ := s.claude(ctx, in.Run, token, limit, in.Prompt, set.Model, set.MaxUSD, work, func(dir string) []string {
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

// claude claims the run's token, runs claude in a run folder with the flags given (in work, a
// worker's work folder, when given), posts progress and usage, uploads the transcript and removes
// the folder. It returns the failure reason to use when no result came, and the run's last result line.
func (s *Steps) claude(ctx context.Context, wf, token string, limit time.Duration, prompt, model string, maxUSD float64, work string, flags func(dir string) []string) (string, runResult) {
	core := s.Env.Core
	root := s.Scratch
	if root == "" {
		root = filepath.Join(os.TempDir(), "pw-runs")
		if InContainer() {
			root = "/var/lib/pw/runs"
		}
	}
	dir, err := fresh(root, town.RunFolder(wf, token, "run"))
	if err != nil {
		return "run folder: " + err.Error(), runResult{}
	}
	defer os.RemoveAll(dir)
	home := filepath.Join(dir, "home")
	if err := os.Mkdir(home, 0o777); err != nil {
		return "run folder: " + err.Error(), runResult{}
	}
	os.Chmod(home, 0o777) // claude (uid agent) writes its state here; nothing else is writable to it
	args := append(slices.Clone(s.Claude), "-p", "--output-format", "stream-json", "--verbose")
	fl := flags(dir)
	if fl == nil {
		return "run folder: its settings could not be written", runResult{}
	}
	args = append(append(args, fl...), "--model", model, "--max-budget-usd", fmt.Sprintf("%.2f", maxUSD), "--", prompt)

	tok, _ := town.ReadSecret(s.Env.Dir, town.SecretClaude)
	cctx, cancel := context.WithTimeout(ctx, limit+10*time.Second)
	defer cancel()
	stopFile := filepath.Join(dir, "stop")
	wrapped := append([]string{"-c", agentWrap, "pw-agent", stopFile, fmt.Sprint(int(limit.Seconds()))}, args...)
	cmd := exec.CommandContext(cctx, "sh", wrapped...)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true} // on the host the runner may kill the group itself
	cmd.Cancel = func() error { return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) }
	cmd.WaitDelay = 5 * time.Second
	cmd.Dir = dir
	cmd.Env = []string{"PATH=" + filepath.Dir(s.Pw) + ":/usr/local/bin:/usr/bin:/bin", "HOME=" + home, "LANG=C.UTF-8", "TERM=dumb",
		"DISABLE_AUTOUPDATER=1", "CLAUDE_CODE_DISABLE_BACKGROUND_TASKS=1", "PW_CORE_URL=" + core.URL, "PW_TOKEN=" + token,
		"CLAUDE_CODE_OAUTH_TOKEN=" + strings.TrimSpace(tok)}
	if work != "" { // a clone the broker made belongs to another uid: git in the container may still use it
		cmd.Dir, cmd.Env = work, append(cmd.Env, "PW_WORK="+work, "GIT_CONFIG_COUNT=1", "GIT_CONFIG_KEY_0=safe.directory", "GIT_CONFIG_VALUE_0=*")
	}
	cmd.Env = append(cmd.Env, s.ExtraEnv...)
	streamF, err1 := os.OpenFile(filepath.Join(dir, "stream.jsonl"), os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	stderrF, err2 := os.OpenFile(filepath.Join(dir, "stderr"), os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err := errors.Join(err1, err2); err != nil {
		return "run folder: " + err.Error(), runResult{}
	}
	prog := &progress{}
	cmd.Stdout, cmd.Stderr = io.MultiWriter(streamF, prog), stderrF
	if InContainer() {
		AsAgent(cmd)
	}
	done, why := make(chan struct{}), make(chan string, 1)
	// why: the runner stopped the run, because the core ended the run or its cost passed the cap
	stop := func() { os.WriteFile(stopFile, nil, 0o644) }
	go func() { why <- s.postProgress(ctx, wf, prog, maxUSD, done, stop) }()
	started := time.Now()
	runErr := cmd.Run()
	close(done)
	killed := <-why
	if killed == "" && time.Since(started) >= limit {
		killed = "timed-out"
	}
	streamF.Close()
	stderrF.Close()

	res := prog.last()
	if res.Model == "" {
		res.Model = model
	}
	if _, err := core.Do(ctx, "POST", "/v1/runs/"+wf+"/usage", map[string]any{"model": res.Model, "cost_usd": res.Cost,
		"tokens_in": res.In, "tokens_out": res.Out, "tools": prog.toolCounts()}, nil); err != nil {
		s.Env.Log.Warn("usage", "run", wf, "err", err)
	}
	s.upload(ctx, wf, dir)
	if killed != "" {
		return killed, res
	}
	return failReason(res, runErr, cctx.Err()), res
}

// agentWrap runs claude (as uid agent in the image) in its own session, with every file it makes
// writable by the local runner (umask 000: a worker's work folder is shared), and kills that whole
// process group when the runner creates the stop file (pw stop, the run's cost cap) or after
// MaxRun: in the image the runner cannot signal uid agent (no CAP_KILL), so the wrapper, running
// as agent beside claude, does it. Arguments: the stop file, MaxRun in seconds, the command.
const agentWrap = `umask 000; stop=$1 end=$(( $(date +%s) + $2 )); shift 2
if command -v setsid >/dev/null 2>&1; then setsid "$@" & else "$@" & fi
pid=$!
( while [ ! -e "$stop" ] && [ "$(date +%s)" -lt "$end" ]; do sleep 1; done
  kill -KILL -$pid 2>/dev/null || kill -KILL $pid ) >/dev/null 2>&1 &
w=$!
wait $pid; rc=$?
kill $w 2>/dev/null
exit $rc`

// fresh makes the folder name under root, new for its run: one found there is refused. Root is 0711:
// another uid reaches a folder in it only by its name (town.RunFolder).
func fresh(root, name string) (string, error) {
	if err := os.MkdirAll(root, 0o711); err != nil {
		return "", err
	}
	os.Chmod(root, 0o711)
	d := filepath.Join(root, name)
	if err := os.Mkdir(d, 0o711); err != nil {
		return "", fmt.Errorf("%s: it must not exist before its run: %w", d, err)
	}
	return d, nil
}

// sweep kills every process of uid agent and removes its temporary files, in a container (as uid
// agent: the runner may not signal it). kill -1 signals all the caller may, but itself.
func sweep() {
	if !InContainer() {
		return
	}
	c := exec.Command("sh", "-c", "kill -9 -1; find /tmp /var/tmp /dev/shm -mindepth 1 -user agent -delete; exit 0")
	c.Env = []string{"PATH=/usr/local/bin:/usr/bin:/bin"}
	AsAgent(c)
	c.Run()
}

// failReason is the reason a run failed that ended without a result.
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

// ProgressEvery is how often a run posts its progress and learns whether the core still has it going.
var ProgressEvery = 5 * time.Second

// postProgress posts {turns, cost_usd, last, at} every 5 s while the run lives ({} when nothing
// changed: no write). It stops the run (kill) when the core says the run has ended (pw stop
// cancelled it) or when a result line's cost passed the run's cap, and says why.
func (s *Steps) postProgress(ctx context.Context, wf string, p *progress, maxUSD float64, done <-chan struct{}, kill func()) string {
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
			if _, err := s.Env.Core.Do(ctx, "POST", "/v1/runs/"+wf+"/progress", body, &st); err == nil {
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
func (s *Steps) upload(ctx context.Context, wf, dir string) {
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
			err := s.Env.Core.Put(ctx, "/v1/runs/"+wf+"/transcript?file="+f, "application/gzip", gz.Bytes())
			if err == nil {
				break
			}
			s.Env.Log.Warn("transcript upload", "run", wf, "file", f, "try", try+1, "err", err)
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
