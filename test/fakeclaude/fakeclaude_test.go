package fakeclaude

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

// result is the part of claude's final stream-json line a runner reads.
type result struct {
	Type         string  `json:"type"`
	Subtype      string  `json:"subtype"`
	IsError      bool    `json:"is_error"`
	NumTurns     int     `json:"num_turns"`
	TotalCostUSD float64 `json:"total_cost_usd"`
	Usage        struct {
		InputTokens  int `json:"input_tokens"`
		OutputTokens int `json:"output_tokens"`
	} `json:"usage"`
}

type run struct {
	lines       []map[string]any
	last        result
	results     int
	toolResults int
	exit        int
	out         string
}

// replay runs the fake with args and env, and reads its stream as a runner would: every line is
// JSON; the last "result" line is the run's total.
func replay(t *testing.T, env []string, args ...string) run {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("fakeclaude is a POSIX shell script")
	}
	cmd := exec.Command("./claude", args...)
	cmd.Env = append(os.Environ(), env...)
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	err := cmd.Run()
	r := run{out: stdout.String()}
	var ee *exec.ExitError
	if errors.As(err, &ee) {
		r.exit = ee.ExitCode()
	} else if err != nil {
		t.Fatalf("run fakeclaude: %v", err)
	}
	sc := bufio.NewScanner(&stdout)
	sc.Buffer(make([]byte, 1<<20), 8<<20)
	for sc.Scan() {
		var m map[string]any
		if err := json.Unmarshal(sc.Bytes(), &m); err != nil {
			t.Fatalf("line is not JSON: %v: %.200s", err, sc.Text())
		}
		r.lines = append(r.lines, m)
		switch m["type"] {
		case "result":
			r.results++
			if err := json.Unmarshal(sc.Bytes(), &r.last); err != nil {
				t.Fatal(err)
			}
		case "user":
			if strings.Contains(sc.Text(), `"tool_result"`) {
				r.toolResults++
			}
		}
	}
	if err := sc.Err(); err != nil {
		t.Fatal(err)
	}
	if r.results == 0 {
		t.Fatalf("no result line; stderr: %s", stderr.String())
	}
	return r
}

func TestReplayFindingReadsCost(t *testing.T) {
	r := replay(t, []string{"FAKECLAUDE_FIXTURE=finding"}, "-p", "--output-format", "stream-json", "--verbose", "investigate")
	if r.exit != 0 || r.last.Subtype != "success" || r.last.IsError {
		t.Fatalf("exit %d, subtype %q, is_error %v", r.exit, r.last.Subtype, r.last.IsError)
	}
	if r.last.TotalCostUSD < 0.0044 || r.last.TotalCostUSD > 0.0045 {
		t.Errorf("total_cost_usd = %v, want 0.00444414 (as recorded)", r.last.TotalCostUSD)
	}
	if r.last.Usage.OutputTokens == 0 {
		t.Error("usage.output_tokens is 0")
	}
	if first := r.lines[0]; first["type"] != "system" || first["subtype"] != "init" {
		t.Errorf("first line is %v/%v, want system/init", first["type"], first["subtype"])
	}
	if !strings.Contains(r.out, "pw result") {
		t.Error("the finding run should call pw result")
	}
}

func TestMaxTurnsCutsTheStream(t *testing.T) {
	r := replay(t, []string{"FAKECLAUDE_FIXTURE=finding"}, "-p", "--max-turns", "3", "investigate")
	if r.exit != 1 || r.last.Subtype != "error_max_turns" || !r.last.IsError {
		t.Fatalf("exit %d, subtype %q", r.exit, r.last.Subtype)
	}
	if r.toolResults != 3 || r.last.NumTurns != 4 {
		t.Errorf("tool results %d, num_turns %d; want 3 and 4 as claude reports", r.toolResults, r.last.NumTurns)
	}
	// A cap the run stays under changes nothing.
	r = replay(t, []string{"FAKECLAUDE_FIXTURE=question"}, "-p", "--max-turns=30", "x")
	if r.exit != 0 || r.last.Subtype != "success" {
		t.Errorf("under the cap: exit %d, subtype %q", r.exit, r.last.Subtype)
	}
}

func TestFixtureChosenByPrompt(t *testing.T) {
	r := replay(t, nil, "-p", "--model", "haiku", "Step 2. fixture:question please")
	if !strings.Contains(r.out, `pw question`) {
		t.Error("fixture:question in the prompt did not pick the question fixture")
	}
	r = replay(t, nil, "-p", "When unsure, ask the overseer.")
	if !strings.Contains(r.out, `pw question`) {
		t.Error("keyword in the prompt did not pick the question fixture")
	}
}

func TestPromptOnStdin(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX shell script")
	}
	cmd := exec.Command("./claude", "-p", "--output-format", "stream-json")
	cmd.Stdin = strings.NewReader("the core is down, fixture:failure")
	out, err := cmd.Output()
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Contains(out, []byte("core unreachable")) {
		t.Error("prompt on stdin did not pick the failure fixture")
	}
}

func TestBudgetAndExitCodes(t *testing.T) {
	r := replay(t, []string{"FAKECLAUDE_FIXTURE=budget"}, "-p", "x")
	if r.exit != 1 || r.last.Subtype != "error_max_budget_usd" {
		t.Errorf("budget: exit %d, subtype %q", r.exit, r.last.Subtype)
	}
	// The backgrounded run has two result lines; the last is the total.
	r = replay(t, []string{"FAKECLAUDE_FIXTURE=backgrounded"}, "-p", "x")
	if r.results != 2 {
		t.Errorf("backgrounded: %d result lines, want 2", r.results)
	}
}

func TestEveryFixtureEndsWithACost(t *testing.T) {
	files, _ := filepath.Glob("fixtures/*.jsonl")
	if len(files) < 4 {
		t.Fatalf("want at least 4 fixtures, have %d", len(files))
	}
	for _, f := range files {
		name := strings.TrimSuffix(filepath.Base(f), ".jsonl")
		t.Run(name, func(t *testing.T) {
			r := replay(t, []string{"FAKECLAUDE_FIXTURE=" + name}, "-p", "x")
			if r.last.TotalCostUSD <= 0 {
				t.Errorf("total_cost_usd = %v", r.last.TotalCostUSD)
			}
			if r.last.IsError != (r.exit != 0) {
				t.Errorf("is_error %v but exit %d (claude exits 1 on an error result)", r.last.IsError, r.exit)
			}
		})
	}
}

func TestMissingFixture(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX shell script")
	}
	cmd := exec.Command("./claude", "-p", "x")
	cmd.Env = append(os.Environ(), "FAKECLAUDE_FIXTURE=nope")
	if err := cmd.Run(); err == nil {
		t.Error("a missing fixture should fail")
	}
}
