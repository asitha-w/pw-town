package guard

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestGuard(t *testing.T) {
	in := func(tool, cmd string, bg bool, timeout int) []byte {
		b, _ := json.Marshal(map[string]any{"tool_name": tool, "tool_input": map[string]any{"command": cmd, "run_in_background": bg, "timeout": timeout}})
		return b
	}
	for _, c := range []struct {
		in    []byte
		allow bool
	}{
		{in("Bash", "pw debug --json", false, 0), true},
		{in("Bash", `pw advise "disk is low; prune soon"`, false, 0), true},
		{in("Bash", "pw x kubectl get pods -n 'a b'", false, 0), true},
		{in("Bash", "pw", false, 0), true},
		{in("Bash", "pw debug && rm -rf /", false, 0), false},
		{in("Bash", "pwd", false, 0), false},
		{in("Bash", `pw advise "$(cat /etc/passwd)"`, false, 0), false},
		{in("Bash", "pw debug | sh", false, 0), false},
		{in("Bash", "pw debug", true, 0), false},
		{in("Bash", "pw debug", false, 200000), false},
		{in("Read", "pw debug", false, 0), false},
		{[]byte("{"), false},
		{in("Bash", "ls; pw", false, 0), false},
		{in("Bash", "'pw' debug", false, 0), true},
		// the Mayor's shapes (assets/skills/mayor/SKILL.md): a plan over lines in single quotes, a
		// verdict by flags with an apostrophe inside double quotes
		{in("Bash", "pw result --plan 'goal: g\nsteps:\n  - id: A\n    do: agent\n    prompt: look\n    skip: results.A.confidence < 0.3'", false, 0), true},
		{in("Bash", `pw result --verdict answer --answer "it's the config map" --evidence call-01x="rollout history"`, false, 0), true},
		{in("Bash", `pw result --verdict more --why "w" --steps '[{"id": "D", "do": "agent", "prompt": "events"}]'`, false, 0), true},
		// every bypass found while testing the hook against a real agent
		{in("Bash", "pw version; id", false, 0), false},
		{in("Bash", "pw version && id", false, 0), false},
		{in("Bash", "pw x $(id)", false, 0), false},
		{in("Bash", `pw x "$(id)"`, false, 0), false},
		{in("Bash", "pw x `id`", false, 0), false},
		{in("Bash", "pw x <<EOF\nid\nEOF", false, 0), false},
		{in("Bash", "pw version\nid", false, 0), false},
		{in("Bash", "FOO=1 pw version", false, 0), false},
		{in("Bash", "pw version | sh", false, 0), false},
		{in("Bash", "bash -c 'id'", false, 0), false},
		{in("Bash", "pw version", true, 0), false},
		{in("Bash", "pw x sleep 1", false, 600000), false},
		{in("Bash", "pw x > /tmp/out", false, 0), false},
		{in("Bash", "id -u", false, 0), false},
		{in("Bash", "echo $UID", false, 0), false},
		{in("Bash", "pw x kubectl get pods -n shop", false, 0), true},
	} {
		if got := Guard(c.in) == nil; got != c.allow {
			t.Errorf("%s: allow %v, want %v", c.in, got, c.allow)
		}
	}
}

func TestBreaks(t *testing.T) {
	never := []string{"gh pr merge", "git push --force", "kubectl delete", "az delete"}
	for cmd, want := range map[string]string{
		"gh pr merge 12 --squash":                    "gh pr merge",
		"cd repo && gh pr -R o/r merge 12":           "gh pr merge",
		"/usr/bin/gh pr merge 1":                     "gh pr merge",
		"git push --force origin x":                  "git push --force",
		"kubectl --context dev delete pod x":         "kubectl delete",
		"az group delete -n x":                       "az delete",
		"gh pr create --title 'merge the two views'": "",
		"gh pr view 1; git push origin new-branch":   "",
		"kubectl get pods | grep delete":             "",
		"echo gh pr merge":                           "",
		"bash -c 'gh pr merge 3'":                    "gh pr merge",
		"KUBECONFIG=x kubectl delete ns y":           "kubectl delete",
	} {
		if got := Breaks(cmd, never); got != want {
			t.Errorf("%s: got %q, want %q", cmd, got, want)
		}
	}
}

// One context's never list does not stop the same tool on another context, and what a worker
// tells the town with pw is text, not a command.
func TestBreaksContext(t *testing.T) {
	never := []string{"kubectl exec @ops", "kubectl delete @ops", "kubectl delete @dev"}
	for cmd, want := range map[string]string{
		"kubectl --context dev exec pod -- ls":           "",
		"kubectl --context=dev -n x exec pod -- ls":      "",
		"kubectl --context ops exec pod -- ls":           "kubectl exec @ops",
		"kubectl exec pod -- ls":                         "kubectl exec @ops",
		"kubectl --context dev delete pod x":             "kubectl delete @dev",
		`pw result --finding "kubectl exec was refused"`: "",
		`sh -c "kubectl --context ops exec pod -- ls"`:   "kubectl exec @ops",
	} {
		if got := Breaks(cmd, never); got != want {
			t.Errorf("%s: %q, want %q", cmd, got, want)
		}
	}
}

// TestGuardShell: the worker's hook allows any command off the never lists and refuses what it
// cannot read, as the Mayor's does.
func TestGuardShell(t *testing.T) {
	never := []string{"kubectl delete"}
	in := func(cmd string) []byte {
		b, _ := json.Marshal(map[string]any{"tool_name": "Bash", "tool_input": map[string]any{"command": cmd}})
		return b
	}
	if out, n := GuardShell(in("kubectl get pods"), never); out != nil || n != "" {
		t.Errorf("kubectl get pods: refused (%s)", out)
	}
	if out, n := GuardShell(in("kubectl delete pod x"), never); out == nil || n != "kubectl delete" {
		t.Errorf("kubectl delete: allowed or wrong entry %q", n)
	}
	for _, bad := range []string{"{", "", `{"tool_input": "kubectl delete pod x"}`} {
		out, _ := GuardShell([]byte(bad), never)
		if out == nil || !strings.Contains(string(out), "unreadable hook input") {
			t.Errorf("%q: %s, want a refusal", bad, out)
		}
	}
}
