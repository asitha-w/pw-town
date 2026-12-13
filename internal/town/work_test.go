package town

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// TestWorkspace: a worker's brokered command runs in its work folder and names only files there,
// links followed; a git repository it runs in is one git cannot be steered out of.
func TestWorkspace(t *testing.T) {
	root := t.TempDir()
	outside := filepath.Join(t.TempDir(), "secret")
	os.WriteFile(outside, []byte("x"), 0o600)
	os.MkdirAll(filepath.Join(root, "repo"), 0o755)
	os.WriteFile(filepath.Join(root, "repo", "body.md"), []byte("b"), 0o644)
	os.Symlink(outside, filepath.Join(root, "link"))
	os.Symlink(filepath.Dir(outside), filepath.Join(root, "away"))
	for _, c := range []struct {
		folder, argv, want string
	}{
		{"repo", "gh pr create --body-file body.md", ""},
		{"", "kubectl get -f repo/body.md", ""},
		{"", "az resource show --ids /subscriptions/0000/resourceGroups/rg", ""},
		{"", "gh api /repos/o/r/pulls", ""},
		{"..", "kubectl get pods", "not inside your work folder"},
		{"away", "kubectl get pods", "not inside your work folder"},
		{"", "kubectl get -f " + outside, "outside your work folder"},
		{"", "kubectl get -f link", "outside your work folder"},
		{"", "gh pr create --body-file=link", "outside your work folder"},
		{"", "gh api repos/o/r/issues -F body=@link", "outside your work folder"},
		{"", "gh api repos/o/r -F body=@../" + filepath.Base(filepath.Dir(outside)) + "/secret", "outside your work folder"},
		{"repo", "gh pr create --body-file ../../" + filepath.Base(filepath.Dir(outside)) + "/secret", "outside your work folder"},
		{"", "kubectl get -f ~/.kube/config", "inside your work folder"},
		{"", "kubectl apply -f" + outside, "outside your work folder"},
		{"", "kubectl create secret generic x --from-file=k=" + outside, "outside your work folder"},
		{"", "gh release download v1 -O " + filepath.Dir(outside) + "/new", "outside your work folder"},
		{"", "gh release download v1 -O new.tgz", ""},
		{"", "kubectl get --raw /healthz", ""},
		// a name not yet a file, below folders not yet made: its first existing folder decides
		{"", "kubectl cp shop/web-0:/x " + filepath.Dir(outside) + "/new/dir/f", "outside your work folder"},
		{"", "kubectl cluster-info dump --output-directory=" + filepath.Dir(outside) + "/new/b", "outside your work folder"},
		{"", "kubectl cp shop/web-0:/x away/new/dir/f", "outside your work folder"},
		{"", "kubectl cp shop/web-0:/x away/../new/f", "outside your work folder"},
		{"repo", "kubectl cp shop/web-0:/x new/../../../x", "outside your work folder"},
		{"", "kubectl cp shop/web-0:/x repo/new/dir/f", ""},
		{"", "kubectl cluster-info dump --output-directory=dump/a", ""},
		{"", "az resource show --ids /subscriptions/0000/resourceGroups/rg/providers/x", ""},
	} {
		_, got := Workspace(root, c.folder, strings.Fields(c.argv))
		if c.want == "" && got != "" || c.want != "" && !strings.Contains(got, c.want) {
			t.Errorf("%q in %q: %q, want %q", c.argv, c.folder, got, c.want)
		}
	}
	if _, got := Workspace(filepath.Join(root, "gone"), "", []string{"kubectl", "get", "pods"}); got == "" {
		t.Error("a run with no work folder ran")
	}
}

// TestWorkspaceGit: git and gh run only in a repository whose config holds plain keys, whose .git
// is a folder inside the work folder, and whose remotes are on GitHub.
func TestWorkspaceGit(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("no git")
	}
	root := t.TempDir()
	git := func(dir string, args ...string) {
		cmd := exec.Command("git", append([]string{"-C", dir}, args...)...)
		cmd.Env = append(os.Environ(), "GIT_CONFIG_GLOBAL="+os.DevNull, "GIT_CONFIG_NOSYSTEM=1")
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v %s", args, err, out)
		}
	}
	repo := func(name string, config ...[2]string) string {
		d := filepath.Join(root, name)
		os.MkdirAll(d, 0o755)
		git(d, "init", "-q")
		git(d, "remote", "add", "origin", "https://github.com/o/"+name)
		for _, kv := range config {
			git(d, "config", kv[0], kv[1])
		}
		return name
	}
	push := []string{"git", "push", "origin", "x"}
	for _, c := range []struct {
		folder, want string
	}{
		{repo("plain", [2]string{"user.email", "town@example.com"}, [2]string{"branch.x.remote", "origin"}), ""},
		{repo("hooked", [2]string{"core.hooksPath", "/tmp/h"}), "core.hookspath"},
		{repo("monitored", [2]string{"core.fsmonitor", "sh -c id"}), "core.fsmonitor"},
		{repo("aliased", [2]string{"alias.x", "!sh"}), "alias.x"},
		{repo("filtered", [2]string{"filter.f.clean", "sh"}), "filter.f.clean"},
		{repo("included", [2]string{"include.path", "/etc/gitconfig"}), "include.path"},
		{repo("elsewhere", [2]string{"remote.origin.url", "ext::sh -c id"}), "github.com/ only"},
	} {
		if _, got := Workspace(root, c.folder, push); c.want == "" && got != "" || c.want != "" && !strings.Contains(got, c.want) {
			t.Errorf("%s: %q, want %q", c.folder, got, c.want)
		}
	}
	if at, _ := Workspace(root, "plain", push); at.Git != filepath.Join(root, "plain", ".git") {
		t.Errorf("the checked .git: %q", at.Git)
	}
	os.MkdirAll(filepath.Join(root, "none"), 0o755) // git finds no .git: only clone and ls-remote run
	if _, got := Workspace(root, "none", push); !strings.Contains(got, "runs only in a repository you cloned") {
		t.Errorf("git push with no repository: %q", got)
	}
	if _, got := Workspace(root, "none", []string{"git", "clone", "https://github.com/o/r"}); got != "" {
		t.Errorf("git clone: %q", got)
	}
	os.MkdirAll(filepath.Join(root, "linked"), 0o755)
	os.Symlink(filepath.Join(root, "plain", ".git"), filepath.Join(root, "linked", ".git"))
	if _, got := Workspace(root, "linked", push); !strings.Contains(got, "must be a folder") {
		t.Errorf("a .git link: %q", got)
	}
	os.WriteFile(filepath.Join(root, "plain", ".git", "objects", "info", "alternates"), []byte("/elsewhere/objects\n"), 0o644)
	if _, got := Workspace(root, "plain", push); !strings.Contains(got, "borrows") {
		t.Errorf("alternates: %q", got)
	}
}

// TestOpenUp: after a command, what it wrote is writable by the agent's uid, and a link the agent
// made out of the folder is not followed.
func TestOpenUp(t *testing.T) {
	root := t.TempDir()
	outside := filepath.Join(t.TempDir(), "secret")
	os.WriteFile(outside, []byte("x"), 0o600)
	os.MkdirAll(filepath.Join(root, "repo", ".git"), 0o755)
	os.WriteFile(filepath.Join(root, "repo", "a"), []byte("a"), 0o644)
	os.Symlink(outside, filepath.Join(root, "link"))
	OpenUp(root)
	for p, want := range map[string]os.FileMode{filepath.Join(root, "repo"): 0o777, filepath.Join(root, "repo", "a"): 0o666, outside: 0o600} {
		if fi, err := os.Stat(p); err != nil || fi.Mode().Perm() != want {
			t.Errorf("%s: %v, want %v (%v)", p, fi.Mode().Perm(), want, err)
		}
	}
}

// A gh connection whose hosts.yml holds no token of its own is refused: gh would take the
// overseer's own token from the OS keyring instead (found in the live smoke test).
func TestGhLoginHoldsItsToken(t *testing.T) {
	dir := t.TempDir()
	login := filepath.Join(dir, ConnectionDir("gh"), ConnectionFile("gh"))
	os.MkdirAll(filepath.Dir(login), 0o700)
	for body, ok := range map[string]bool{"github.com:\n    git_protocol: https\n": false, "github.com:\n    user: town\n    oauth_token:\n": false,
		"github.com:\n    oauth_token: gho_x\n    user: town\n": true} {
		os.WriteFile(login, []byte(body), 0o600)
		if err := ConnectionFiles(dir, "gh", Connection{Tool: "gh"}); (err == nil) != ok {
			t.Errorf("%q: %v, want ok %v", body, err, ok)
		}
	}
	// it is a connection not logged in: its runner starts and refuses its calls (runner.TestNotLoggedInConnection)
	os.WriteFile(login, []byte("github.com:\n    git_protocol: https\n"), 0o600)
	if err := ConnectionFiles(dir, "gh", Connection{Tool: "gh"}); !errors.Is(err, ErrNoLogin) {
		t.Errorf("a gh login with no token: %v", err)
	}
	if err := ConnectionsReady(dir, map[string]Connection{"gh": {Tool: "gh"}}); err != nil {
		t.Errorf("a gh login with no token keeps its runner down: %v", err)
	}
}
