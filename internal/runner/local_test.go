package runner

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/asitha-w/pw-town/internal/api/client"
	"github.com/asitha-w/pw-town/internal/flow"
	"github.com/asitha-w/pw-town/internal/town"
)

// TestBrokeredGitRunsNothingTheRepositoryNames: a worker writes the repository the broker runs git
// in, on the host, as the overseer. For each way a repository's config or files can make git run a
// program, the payload runs under plain git (so the case is real) and never through the broker:
// neither as the worker hands it over (town.Workspace refuses it, or git never reads it) nor when
// the worker rewrites the repository after the check (the runner's git environment alone).
func TestBrokeredGitRunsNothingTheRepositoryNames(t *testing.T) {
	path := os.Getenv("PATH")
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("no git")
	}
	dir, c := setup(t)
	t.Setenv("PATH", path)
	gh := filepath.Join(dir, town.ConnectionDir("gh"), "gh")
	os.MkdirAll(gh, 0o700)
	os.WriteFile(filepath.Join(gh, "hosts.yml"), []byte("github.com:\n    oauth_token: gho_x\n    user: town\n"), 0o600)
	c.Connections["gh"] = town.Connection{Tool: "gh"}
	carrier := &Carrier{Dir: dir, Held: c.Held("local")}
	asks := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("WWW-Authenticate", `Basic realm="x"`)
		w.WriteHeader(http.StatusUnauthorized)
	}))
	defer asks.Close()

	ran := filepath.Join(t.TempDir(), "ran")
	plain := func(at string, args ...string) {
		cmd := exec.Command("git", args...)
		cmd.Dir, cmd.Env = at, []string{"PATH=" + path, "HOME=" + t.TempDir(), "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=" + os.DevNull, "GIT_TERMINAL_PROMPT=0"}
		cmd.CombinedOutput()
	}
	repo := func(at string, config ...string) {
		os.MkdirAll(at, 0o755)
		plain(at, "init", "-q")
		plain(at, "remote", "add", "origin", "https://github.com/o/r")
		for i := 0; i < len(config); i += 2 {
			plain(at, "config", config[i], config[i+1])
		}
	}
	bare := func(at string, config string) {
		os.MkdirAll(filepath.Join(at, "objects"), 0o755)
		os.MkdirAll(filepath.Join(at, "refs", "heads"), 0o755)
		os.WriteFile(filepath.Join(at, "HEAD"), []byte("ref: refs/heads/main\n"), 0o644)
		os.WriteFile(filepath.Join(at, "config"), []byte("[core]\n\trepositoryformatversion = 0\n\tbare = true\n"+config), 0o644)
	}
	ext := "[protocol \"ext\"]\n\tallow = always\n[remote \"origin\"]\n\turl = ext::sh -c touch% " + ran + "\n"
	hook := func(at string) {
		os.MkdirAll(at, 0o755)
		os.WriteFile(filepath.Join(at, "pre-commit"), []byte("#!/bin/sh\ntouch "+ran+"\n"), 0o755)
	}
	committed := func(w string) {
		os.WriteFile(filepath.Join(w, "a"), []byte("a"), 0o644)
		plain(w, "-c", "user.name=t", "-c", "user.email=t@example.com", "add", "a")
		plain(w, "-c", "user.name=t", "-c", "user.email=t@example.com", "commit", "-qm", "a")
	}
	for _, v := range []struct {
		name, folder string
		make         func(w string)
		argv         []string
	}{
		{"the work folder is a bare repository", "", func(w string) { bare(w, ext) }, []string{"git", "ls-remote", "origin"}},
		{"a bare repository below a checked one", "sub", func(w string) { repo(w); bare(filepath.Join(w, "sub"), ext) }, []string{"git", "ls-remote", "origin"}},
		{"a bare repository whose .git is empty", "", func(w string) { bare(w, ext); os.MkdirAll(filepath.Join(w, ".git"), 0o755) }, []string{"git", "ls-remote", "origin"}},
		{"an ext remote", "", func(w string) { repo(w, "protocol.ext.allow", "always", "remote.origin.url", "ext::sh -c touch% "+ran) }, []string{"git", "ls-remote", "origin"}},
		{"a remote helper by vcs", "", func(w string) {
			repo(w, "protocol.ext.allow", "always", "remote.origin.vcs", "ext", "remote.origin.url", "sh -c touch% "+ran)
		}, []string{"git", "ls-remote", "origin"}},
		{"an included config", "", func(w string) {
			repo(w, "include.path", "evil")
			plain(w, "remote", "remove", "origin")
			os.WriteFile(filepath.Join(w, ".git", "evil"), []byte(ext), 0o644)
		}, []string{"git", "ls-remote", "origin"}},
		{"an ssh command", "", func(w string) {
			repo(w, "protocol.ssh.allow", "always", "remote.origin.url", "ssh://example.invalid/r", "core.sshCommand", "touch "+ran)
		}, []string{"git", "ls-remote", "origin"}},
		{"a local upload-pack", "", func(w string) {
			repo(w, "protocol.file.allow", "always", "remote.origin.url", w, "remote.origin.uploadpack", "touch "+ran+";")
		}, []string{"git", "ls-remote", "origin"}},
		{"a credential helper", "", func(w string) { repo(w, "http.sslVerify", "false", "credential.helper", "!touch "+ran) }, []string{"git", "ls-remote", asks.URL + "/r"}},
		{"an fsmonitor", "", func(w string) { repo(w, "core.fsmonitor", "touch "+ran); committed(w) }, []string{"git", "status"}},
		{"a hook in .git/hooks", "", func(w string) { repo(w); hook(filepath.Join(w, ".git", "hooks")) }, []string{"git", "commit", "--allow-empty", "-qm", "x"}},
		{"a hooks path", "", func(w string) { repo(w, "core.hooksPath", filepath.Join(w, "h")); hook(filepath.Join(w, "h")) }, []string{"git", "commit", "--allow-empty", "-qm", "x"}},
	} {
		run := strings.ReplaceAll(v.name, " ", "-")
		w := filepath.Join(dir, town.WorkDir, run)
		v.make(w)
		plain(w, "config", "--local", "user.email", "t@example.com") // git commit needs one; a plain key
		plain(filepath.Join(w, v.folder), v.argv[1:]...)
		if _, err := os.Stat(ran); err != nil {
			t.Fatalf("%s: plain git did not run the payload, so the case proves nothing", v.name)
		}
		os.Remove(ran)
		out := carrier.run(context.Background(), flow.Handoff{CommandIn: flow.CommandIn{ID: run, Run: run, Folder: v.folder, Connection: "gh", Argv: v.argv, TimeoutS: 10}, Tool: "gh"})
		if _, err := os.Stat(ran); err == nil {
			t.Errorf("%s: the broker ran the payload (%+v)", v.name, out)
			os.Remove(ran)
		}
		// the worker rewrites the repository after the check: the runner's git environment alone holds
		at := town.Place{Dir: filepath.Join(w, v.folder), Root: w}
		if fi, err := os.Stat(filepath.Join(w, ".git", "config")); err == nil && !fi.IsDir() {
			at.Git = filepath.Join(w, ".git")
		}
		call := client.Call{Connection: "gh", Tool: "git", Argv: v.argv[1:]}
		Local(context.Background(), dir, c, &call, at, 10e9)
		if _, err := os.Stat(ran); err == nil {
			t.Errorf("%s: git ran the payload after the check (%s)", v.name, call.Stderr)
			os.Remove(ran)
		}
	}
}

// TestSessionGitRunsInAnEmptyFolder: the overseer's own pw x, and the Doctor, run in an empty folder
// of their own, never in the shared temporary folder, where anyone could leave a repository for git
// to find (and git would look above it).
func TestSessionGitRunsInAnEmptyFolder(t *testing.T) {
	path := os.Getenv("PATH")
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("no git")
	}
	dir, c := setup(t)
	t.Setenv("PATH", path)
	gh := filepath.Join(dir, town.ConnectionDir("gh"), "gh")
	os.MkdirAll(gh, 0o700)
	os.WriteFile(filepath.Join(gh, "hosts.yml"), []byte("github.com:\n    oauth_token: gho_x\n    user: town\n"), 0o600)
	c.Connections["gh"] = town.Connection{Tool: "gh"}
	tmp, ran := t.TempDir(), filepath.Join(t.TempDir(), "ran")
	t.Setenv("TMPDIR", tmp)
	for _, f := range []string{"objects", "refs/heads"} {
		os.MkdirAll(filepath.Join(tmp, f), 0o755)
	}
	os.WriteFile(filepath.Join(tmp, "HEAD"), []byte("ref: refs/heads/main\n"), 0o644)
	os.WriteFile(filepath.Join(tmp, "config"), []byte("[core]\n\tbare = true\n[protocol \"ext\"]\n\tallow = always\n[remote \"origin\"]\n\turl = ext::sh -c touch% "+ran+"\n"), 0o644)
	carrier := &Carrier{Dir: dir, Held: c.Held("local")}
	carrier.run(context.Background(), flow.Handoff{CommandIn: flow.CommandIn{ID: "s", Connection: "gh", Argv: []string{"git", "ls-remote", "origin"}, TimeoutS: 10}, Tool: "gh"})
	AsConnection(dir, c)(context.Background(), "gh", []string{"git", "ls-remote", "origin"})
	if _, err := os.Stat(ran); err == nil {
		t.Fatal("a session's git ran a repository left in the temporary folder")
	}
}

// TestCoversByContent: what a leave covers is read by content, so the same work made again in a
// later step's folder (the folder of the step that asked is gone) is the same, commits made again
// with new ids included, and any change to a file or a commit is named.
func TestCoversByContent(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("no git")
	}
	folder := func(fix, date string) town.Place {
		w := t.TempDir()
		os.WriteFile(filepath.Join(w, "fix.yaml"), []byte(fix), 0o644)
		os.MkdirAll(filepath.Join(w, "manifests"), 0o755)
		os.WriteFile(filepath.Join(w, "manifests", "a.yaml"), []byte("a"), 0o644)
		for _, args := range [][]string{{"init", "-q", "-b", "fix"}, {"add", "fix.yaml"}, {"-c", "user.name=t", "-c", "user.email=t@example.com", "commit", "-qm", "fix"}} {
			cmd := exec.Command("git", args...)
			cmd.Dir, cmd.Env = w, append(os.Environ(), "GIT_CONFIG_GLOBAL="+os.DevNull, "GIT_COMMITTER_DATE="+date, "GIT_AUTHOR_DATE="+date)
			if out, err := cmd.CombinedOutput(); err != nil {
				t.Fatalf("git %v: %s", args, out)
			}
		}
		return town.Place{Dir: w, Root: w, Git: filepath.Join(w, ".git")}
	}
	argv := []string{"kubectl", "apply", "-f", "fix.yaml", "-f", "manifests"}
	push := []string{"git", "push", "origin", "fix"}
	a, b, c := folder("x: 1\n", "2026-01-01T00:00:00Z"), folder("x: 1\n", "2026-02-02T00:00:00Z"), folder("x: 2\n", "2026-01-01T00:00:00Z")
	was := Covers(a, argv)
	if len(was) != 2 || was[0].Name != "fix.yaml" || was[0].Text != "x: 1\n" || was[1].Name != "manifests/a.yaml" {
		t.Fatalf("covers: %+v", was)
	}
	if d := differ(was, Covers(b, argv)); d != "" {
		t.Errorf("the same files in another folder differ: %s", d)
	}
	if d := differ(was, Covers(c, argv)); d != "fix.yaml" {
		t.Errorf("a changed file: %q", d)
	}
	if d := differ(Covers(a, push), Covers(b, push)); d != "" {
		t.Errorf("the same commit made again differs: %s", d)
	}
	if d := differ(Covers(a, push), Covers(c, push)); d != "commits pushed from fix" {
		t.Errorf("a commit with other content: %q", d)
	}
}
