package guard

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"
)

// Guard is `pw guard-bash`, the PreToolUse hook of every agent run: it allows a Bash
// command only when it is exactly one plain `pw` invocation, never in the background and never
// with a timeout over 120 s. It fails closed: anything it cannot parse is denied. It returns
// the hook's stdout (empty when allowed).
func Guard(in []byte) []byte { return deny(guardReason(in)) }

// GuardShell is the hook of a worker that runs with the overseer's shell: any tool and any command
// but one that breaks a connection's never list. It returns the hook's stdout and the entry broken.
func GuardShell(in []byte, never []string) ([]byte, string) {
	var h struct {
		ToolInput struct {
			Command string `json:"command"`
		} `json:"tool_input"`
	}
	json.Unmarshal(in, &h)
	n := Breaks(h.ToolInput.Command, never)
	if n == "" {
		return nil, ""
	}
	return deny(fmt.Sprintf("%q is on a connection's never list: the overseer agreed this is never run. Do not work around it; say so in your finding", n)), n
}

// Breaks is the first never entry cmd runs, or "". An entry is words ("gh pr merge", "az delete"):
// it matches a command of the line (split on ; | & ( ) and newlines outside quotes) whose program
// is the first word and that has the rest after it in that order, so flags between them do not
// hide them. A quoted argument is one word, and is looked into as a command of its own (sh -c "..."),
// but not pw's: what a worker tells the town is text. An entry that ends in "@<context>" is one
// connection's: it stands when the command names that context (--context) or none.
func Breaks(cmd string, never []string) string {
	var cmds [][]string
	var words []string
	var cur []rune
	var quote rune
	inWord := false
	end := func(sep bool) {
		if inWord {
			words = append(words, string(cur))
		}
		cur, inWord = nil, false
		if sep && len(words) > 0 {
			cmds, words = append(cmds, words), nil
		}
	}
	for _, r := range cmd {
		switch {
		case quote != 0:
			if r == quote {
				quote = 0
			} else {
				cur = append(cur, r)
			}
		case r == '\'' || r == '"':
			quote, inWord = r, true
		case r == ' ' || r == '\t':
			end(false)
		case strings.ContainsRune(";|&\n()`", r):
			end(true)
		default:
			cur, inWord = append(cur, r), true
		}
	}
	end(true)
	for _, w := range cmds {
		for len(w) > 1 && strings.Contains(w[0], "=") { // VAR=x before the program
			w = w[1:]
		}
		named := context(w)
		for _, n := range never {
			want := strings.Fields(n)
			if w[0] != want[0] && !strings.HasSuffix(w[0], "/"+want[0]) {
				continue
			}
			if at, ok := strings.CutPrefix(want[len(want)-1], "@"); ok {
				if want = want[:len(want)-1]; named != "" && named != at {
					continue
				}
			}
			want = want[1:]
			for _, a := range w[1:] {
				if len(want) > 0 && strings.EqualFold(a, want[0]) {
					want = want[1:]
				}
			}
			if len(want) == 0 {
				return n
			}
		}
		if w[0] == "pw" || strings.HasSuffix(w[0], "/pw") {
			continue
		}
		for _, a := range w[1:] {
			if strings.ContainsAny(a, " \t") {
				if n := Breaks(a, never); n != "" {
					return n
				}
			}
		}
	}
	return ""
}

// context is the context a command names: --context x or --context=x.
func context(w []string) string {
	for i, a := range w {
		if v, ok := strings.CutPrefix(a, "--context="); ok {
			return v
		}
		if a == "--context" && i+1 < len(w) {
			return w[i+1]
		}
	}
	return ""
}

func deny(reason string) []byte {
	if reason == "" {
		return nil
	}
	out, _ := json.Marshal(map[string]any{"hookSpecificOutput": map[string]any{
		"hookEventName": "PreToolUse", "permissionDecision": "deny", "permissionDecisionReason": "pw guard-bash: " + reason}})
	return out
}

func guardReason(in []byte) string {
	var h struct {
		ToolName  string          `json:"tool_name"`
		ToolInput json.RawMessage `json:"tool_input"`
	}
	if json.Unmarshal(in, &h) != nil {
		return "unreadable hook input"
	}
	if h.ToolName != "Bash" {
		return h.ToolName + " is not allowed; only Bash running pw"
	}
	var b struct {
		Command         string `json:"command"`
		Timeout         *int   `json:"timeout"`
		RunInBackground bool   `json:"run_in_background"`
	}
	if json.Unmarshal(h.ToolInput, &b) != nil {
		return "unreadable Bash input"
	}
	if b.RunInBackground {
		return "run_in_background is not allowed"
	}
	if b.Timeout != nil && *b.Timeout > 120000 {
		return "timeout above 120000 ms is not allowed"
	}
	if err := onePW(b.Command); err != nil {
		return "only one plain `pw` command is allowed (" + err.Error() + ")"
	}
	return ""
}

// onePW returns nil when cmd is one plain `pw` invocation: words, single quotes, and double
// quotes without $, ` or \.
func onePW(cmd string) error {
	const (
		normal = iota
		single
		double
	)
	state, inWord := normal, false
	var cur []rune
	var words []string
	end := func() {
		if inWord {
			words = append(words, string(cur))
		}
		cur, inWord = cur[:0], false
	}
	for _, r := range cmd {
		switch state {
		case single:
			if r == '\'' {
				state = normal
			} else {
				cur = append(cur, r)
			}
		case double:
			switch r {
			case '"':
				state = normal
			case '$', '`', '\\':
				return fmt.Errorf("%q inside double quotes", r)
			default:
				cur = append(cur, r)
			}
		default:
			switch r {
			case '\'':
				state, inWord = single, true
			case '"':
				state, inWord = double, true
			case ' ', '\t':
				end()
			case ';', '&', '|', '>', '<', '(', ')', '$', '`', '\\', '\n', '\r', '{', '}', '#', '!':
				return fmt.Errorf("%q outside quotes", r)
			default:
				cur, inWord = append(cur, r), true
			}
		}
	}
	if state != normal {
		return errors.New("unterminated quote")
	}
	end()
	if len(words) == 0 || words[0] != "pw" {
		return errors.New("first word is not pw")
	}
	return nil
}

// AuthFailed reports whether a command that exited with code failed because the connection's login is
// missing or expired, by the tool's own signal.
func AuthFailed(tool string, code int, stderr string) bool {
	switch {
	case code == 0:
		return false
	case tool == "kubectl":
		return strings.Contains(stderr, "Unauthorized") || strings.Contains(stderr, "must be logged in")
	case tool == "az":
		return strings.Contains(stderr, "AADSTS") || strings.Contains(stderr, "az login")
	case tool == "gh":
		return code == 4
	case tool == "gcx":
		return strings.Contains(stderr, "401") || strings.Contains(stderr, "Unauthorized")
	}
	return false
}
