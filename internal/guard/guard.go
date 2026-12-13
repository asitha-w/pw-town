package guard

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"path/filepath"
	"slices"
	"strings"
)

// Guard is `pw guard-bash`, the PreToolUse hook of every agent run, which runs in a container. The
// Mayor (work is "") may run Bash only, exactly one plain `pw` invocation, never in the background
// and never with a timeout over 120 s. A worker (work is its work folder) may also run one plain
// local `git` command, read anywhere in the container, and edit or write files in its work folder;
// everything that reaches a system goes through `pw x`. It fails closed: anything it cannot parse is
// denied. It returns the hook's stdout (empty when allowed).
func Guard(in []byte, work string) []byte { return deny(guardReason(in, work)) }

// Tools a worker has beside Bash; Edit and Write only in its work folder.
var workerTools = map[string]bool{"Read": true, "Glob": true, "Grep": true, "Edit": true, "Write": true}

// remote are the git subcommands that reach a remote: a worker runs them through the broker.
var remote = map[string]bool{"clone": true, "fetch": true, "pull": true, "push": true, "ls-remote": true, "submodule": true}

// Command is why the broker refuses argv as a command of a connection whose tool is tool, or "".
// The first word is exactly the tool (no path: the runner finds it), or git for a gh connection;
// then the tool's floor (floors), which no town.yaml can open. git carries only the subcommands that
// reach GitHub, the options on gitOptions, every URL on https://github.com/.
func Command(tool string, argv []string) string {
	if len(argv) == 0 || argv[0] != tool && !(tool == "gh" && argv[0] == "git") {
		return fmt.Sprintf("the first word must be %s, this connection's tool", map[bool]string{true: "gh or git", false: tool}[tool == "gh"])
	}
	for _, a := range argv {
		if strings.ContainsRune(a, 0) {
			return "an argument holds a NUL byte"
		}
	}
	f, verb := floors[argv[0]], append(argv[:len(argv):len(argv)], "")[1] // "" when there is none
	if f.verbs != nil && !slices.Contains(f.verbs, verb) || slices.Contains(f.notVerbs, verb) {
		first := map[bool]string{true: fmt.Sprintf("options after the verb: write %[1]s get -n x …, not %[1]s -n x get …; ", argv[0])}[strings.HasPrefix(verb, "-")]
		return fmt.Sprintf("%s %q: %sthe broker carries %s %s, the verb first", argv[0], verb, first, argv[0], strings.Join(f.verbs, ", "))
	}
	for _, a := range argv[1:] {
		if a == "--" {
			break // what follows is not the tool's (a command run in a pod)
		}
		if rule := f.refuses(a, verb); rule != "" {
			return argv[0] + " " + rule
		}
	}
	if argv[0] == "kubectl" {
		return rawActs(argv)
	} else if argv[0] == "gh" {
		return ghNames(argv, verb)
	} else if argv[0] != "git" {
		return ""
	}
	for _, a := range argv[2:] {
		name, _, _ := strings.Cut(a, "=")
		if strings.HasPrefix(a, "-") && !slices.Contains(gitOptions[verb], name) {
			return fmt.Sprintf("git %s option %s is not carried (it carries %s)", verb, name, strings.Join(gitOptions[verb], " "))
		}
		if strings.HasPrefix(a, "+") {
			return fmt.Sprintf("%q: a forced refspec is not carried", a)
		}
		if strings.Contains(a, "::") || strings.Contains(a, "@") && strings.Contains(a, ":") {
			return fmt.Sprintf("%q: git reaches https://github.com/ only", a)
		}
	}
	return ""
}

// ghNames is why a gh command that acts on a repository is refused: gh runs in an empty folder, so
// it names the repository (-R owner/repo, or a https://github.com/ URL), and gh pr create its
// branches.
func ghNames(argv []string, verb string) string {
	has := func(long, short string) bool {
		return slices.ContainsFunc(argv[2:], func(a string) bool {
			return a == long || strings.HasPrefix(a, long+"=") || strings.HasPrefix(a, short)
		})
	}
	scoped := strings.Fields("pr issue run workflow release label cache secret variable ruleset")
	if slices.Contains(scoped, verb) && !has("--repo", "-R") && !has("https://github.com/", "https://github.com/") && !has("--org", "-o") {
		return fmt.Sprintf("gh %s runs outside your repository: name it, -R owner/repo", verb)
	}
	if verb == "pr" && len(argv) > 2 && argv[2] == "create" && (!has("--head", "-H") || !has("--base", "-B")) {
		return "gh pr create runs outside your repository: name both branches, --head <branch> (push it first) and --base <branch>"
	}
	return ""
}

// rawActs is why a kubectl --raw path is refused: a segment, decoded as the API server decodes it,
// that acts through the API server rather than reads (a proxy to any HTTP server in the cluster,
// exec, attach, port-forward). kubectl get is a read: without this, such a GET was carried.
func rawActs(argv []string) string {
	for i := 1; i < len(argv) && argv[i] != "--"; i++ {
		v, ok := strings.CutPrefix(argv[i], "--raw=")
		if argv[i] == "--raw" && i+1 < len(argv) {
			v, ok = argv[i+1], true
		}
		p, err := url.PathUnescape(strings.ToLower(v))
		if ok && (err != nil || slices.ContainsFunc(strings.FieldsFunc(p, func(r rune) bool { return strings.ContainsRune("/?;", r) }),
			func(s string) bool { return s == "proxy" || s == "exec" || s == "attach" || s == "portforward" })) {
			return "kubectl --raw " + v + ": a proxy, exec, attach or port-forward acts in the cluster; --raw reads API paths only"
		}
	}
	return ""
}

// refuses is why one argument breaks the floor: a refused word, a refused option in any form
// (--x, --x=v, -x, -xv, or inside a group of short options as pflag reads one), or a URL off the
// verb's list.
func (f floor) refuses(a, verb string) string {
	if prefixes, ok := f.urls[verb]; ok {
		v := a
		if strings.HasPrefix(a, "-") {
			_, v, _ = strings.Cut(a, "=")
		}
		if strings.Contains(v, "//") && !slices.ContainsFunc(prefixes, func(p string) bool { return strings.HasPrefix(v, p) }) {
			return fmt.Sprintf("%q: %s reaches %s only", v, verb, strings.Join(append(prefixes, "a path")[:max(1, len(prefixes))], " "))
		}
	}
	switch {
	case !strings.HasPrefix(a, "-"):
		parts := strings.Split(strings.ReplaceAll(strings.ToLower(a), "connection-string", "connectionstring"), "-")
		if slices.Contains(f.words, a) || slices.ContainsFunc(parts, func(p string) bool { return slices.Contains(f.parts, p) }) {
			return fmt.Sprintf("%s: not through the broker (it prints, moves or widens a login, or runs a program)", a)
		}
	case strings.HasPrefix(a, "--"):
		if name, _, _ := strings.Cut(a, "="); slices.Contains(f.flags, name) || slices.Contains(f.verbFlags[verb], name) {
			return fmt.Sprintf("%s: the connection decides where it points, as whom and what it prints", name)
		}
	default:
		for _, c := range a[1:] {
			if slices.Contains(f.flags, "-"+string(c)) {
				return fmt.Sprintf("-%c: the connection decides where it points, as whom and what it prints", c)
			}
			if strings.ContainsRune(f.short, c) {
				break // the rest is this option's value
			}
		}
	}
	return ""
}

// Never is the never entry argv breaks, or "". An entry is words ("gh pr merge", "az delete"): it
// matches when its program is argv's first word and its other words follow in that order, so flags
// between them do not hide them. Each call is checked against its own connection's list.
func Never(argv, never []string) string {
	for _, n := range never {
		want := strings.Fields(n)
		if len(want) == 0 || len(argv) == 0 || argv[0] != want[0] {
			continue
		}
		want = want[1:]
		for _, a := range argv[1:] {
			if len(want) > 0 && strings.EqualFold(a, want[0]) {
				want = want[1:]
			}
		}
		if len(want) == 0 {
			return n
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

func guardReason(in []byte, work string) string {
	var h struct {
		ToolName  string          `json:"tool_name"`
		ToolInput json.RawMessage `json:"tool_input"`
	}
	if json.Unmarshal(in, &h) != nil {
		return "unreadable hook input"
	}
	if work != "" && workerTools[h.ToolName] {
		var f struct {
			Path string `json:"file_path"`
		}
		json.Unmarshal(h.ToolInput, &f)
		if rel, err := filepath.Rel(work, filepath.Clean(f.Path)); (h.ToolName == "Edit" || h.ToolName == "Write") &&
			(err != nil || !filepath.IsAbs(f.Path) || rel == ".." || strings.HasPrefix(rel, "../")) {
			return h.ToolName + " only in your work folder " + work
		}
		return ""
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
	words, err := plain(b.Command)
	switch {
	case err != nil:
		return "only one plain `pw` command is allowed (" + err.Error() + ")"
	case words[0] == "pw":
		return ""
	case words[0] != "git" || work == "":
		return "only one plain `pw` command is allowed (first word is not pw)"
	case len(words) < 2 || strings.HasPrefix(words[1], "-"):
		return "git: the subcommand first"
	case remote[words[1]]:
		return "git " + words[1] + " reaches a remote: run it through the broker, pw x --connection <gh connection> git " + words[1] + " ..."
	}
	return ""
}

// plain splits cmd when it is one plain command: words, single quotes, and double quotes without
// $ or ` (a backslash in them is read as sh reads it, so \" stays inside the quotes).
func plain(cmd string) ([]string, error) {
	const (
		normal = iota
		single
		double
	)
	state, inWord, esc := normal, false, false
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
			switch {
			case esc: // as sh reads it: \ escapes " \ $ ` and a newline, and stays before anything else
				if esc = false; !strings.ContainsRune("\"\\$`\n", r) {
					cur = append(cur, '\\')
				}
				if r != '\n' {
					cur = append(cur, r)
				}
			case r == '\\':
				esc = true
			case r == '"':
				state = normal
			case r == '$' || r == '`':
				return nil, fmt.Errorf("%q inside double quotes", r)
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
				return nil, fmt.Errorf("%q outside quotes", r)
			default:
				cur, inWord = append(cur, r), true
			}
		}
	}
	if state != normal {
		return nil, errors.New("unterminated quote")
	}
	end()
	if len(words) == 0 {
		return nil, errors.New("no command")
	}
	return words, nil
}
