package guard

import (
	"slices"
	"strings"
)

// Reads beside the floor: which commands of each tool only read. The broker carries a read at
// every level; anything not known here to be a read is a change, which the Work's level and the
// connection's changes decide. Like the floor it is a list: a tool's new verb is a change until
// it is read and added.
var (
	kubectlReads = strings.Fields("get describe logs top events explain version api-resources api-versions cluster-info diff wait")
	kubectlSub   = map[string][]string{"auth": {"can-i", "whoami"}, "rollout": {"status", "history"}}
	ghReads      = strings.Fields("view list diff checks status")
	azReads      = strings.Fields("list show query version")
	gcxReads     = strings.Fields("list get query search show labels values")
	gcxChanges   = strings.Fields("create delete update push pull apply edit set patch import run start stop pause resume silence ack resolve close remove add")
)

// Read reports whether argv, run through a connection of tool, only reads. extra are the
// connection's own reads (town.yaml reads:): a command that begins with exactly one of them, word
// for word, is a read.
func Read(tool string, argv, extra []string) bool {
	for _, e := range extra {
		if w := strings.Fields(e); len(w) > 0 && len(argv) >= len(w) && slices.Equal(argv[:len(w)], w) {
			return true
		}
	}
	if len(argv) < 2 {
		return false
	}
	words := commandWords(argv[1:])
	if len(words) == 0 {
		return false
	}
	switch argv[0] {
	case "kubectl":
		if sub, ok := kubectlSub[words[0]]; ok {
			return len(words) > 1 && slices.Contains(sub, words[1])
		}
		return slices.Contains(kubectlReads, words[0])
	case "git":
		return tool == "gh" && slices.Contains([]string{"clone", "fetch", "ls-remote"}, words[0])
	case "gh":
		switch {
		case words[0] == "status" || words[0] == "search":
			return true
		case words[0] == "api":
			return readMethod(argv[2:], "XfFHpqt", []string{"-f", "-F", "--field", "--raw-field", "--input"})
		}
		return len(words) > 1 && slices.Contains(ghReads, words[1])
	case "az":
		if words[0] == "rest" {
			return len(words) == 1 && readMethod(argv[2:], "mbu", []string{"-b", "--body"})
		}
		return slices.Contains(azReads, words[len(words)-1])
	case "gcx":
		// the verb is the second word (gcx metrics query) or the third (gcx alert rules list); a
		// third word after a change verb is that command's argument
		return words[0] == "commands" || words[0] == "help-tree" || len(words) > 1 && slices.Contains(gcxReads, words[1]) ||
			len(words) > 2 && slices.Contains(gcxReads, words[2]) && !slices.Contains(gcxChanges, words[1])
	}
	return false
}

// commandWords are the words before the first option: the command, as the tool reads its tree.
func commandWords(args []string) []string {
	for i, a := range args {
		if strings.HasPrefix(a, "-") {
			return args[:i]
		}
	}
	return args
}

// readMethod reports whether a raw API call's options keep it a GET: no method other than GET
// (-X/-m, --method, in every form, also inside a group of short options), no option in body
// (which sends one), and no header that overrides the method. values are the short options that
// take a value, so the rest of a group after one is its value.
func readMethod(args []string, values string, body []string) bool {
	method := func(v string) bool { return strings.EqualFold(v, "GET") }
	for i := 0; i < len(args); i++ {
		a, next := args[i], ""
		if i+1 < len(args) {
			next = args[i+1]
		}
		name, val, eq := strings.Cut(a, "=")
		switch {
		case a == "--":
			return true
		case slices.Contains(body, name):
			return false
		case name == "--method":
			if !eq {
				val, i = next, i+1
			}
			if !method(val) {
				return false
			}
		case name == "--header" || name == "--headers":
			if !eq {
				val, i = next, i+1
			}
			if strings.Contains(strings.ToLower(val), "method-override") {
				return false
			}
		case strings.HasPrefix(a, "-") && !strings.HasPrefix(a, "--"):
			for j := 1; j < len(a); j++ {
				c := a[j]
				if slices.Contains(body, "-"+string(c)) {
					return false
				}
				if !strings.ContainsRune(values, rune(c)) {
					continue
				}
				v := a[j+1:]
				if v == "" {
					v, i = next, i+1
				}
				if (c == 'X' || c == 'm') && !method(v) || c == 'H' && strings.Contains(strings.ToLower(v), "method-override") {
					return false
				}
				break
			}
		}
	}
	return true
}
