package town

// A worker's work folder (.pw/work/<run>): what the broker checks before a command runs there.

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
)

// Workspace checks a worker's command against its work folder, root: the folder it runs in and
// every file an argument names (the argument, the part after any =, the value of a short option
// -fVALUE, each without a leading @) must be inside root, links followed; a name that is not yet a
// file must have its first existing folder inside root (other than /), so nothing is written there.
// A git repository git runs in must be one git cannot be steered out of (gitRepo), and git runs
// only in one (clone and ls-remote aside). It returns where the command runs, or why not.
func Workspace(root, folder string, argv []string) (Place, string) {
	real, err := filepath.EvalSymlinks(root)
	if err != nil {
		return Place{}, "the run has no work folder"
	}
	dir, err := filepath.EvalSymlinks(filepath.Join(real, folder))
	if err != nil || !inside(real, dir) {
		return Place{}, fmt.Sprintf("folder %q is not inside your work folder", folder)
	}
	for _, a := range argv[1:] {
		for _, n := range Names(a) {
			if strings.HasPrefix(n, "~") {
				return Place{}, fmt.Sprintf("%q: name files inside your work folder", a)
			}
			if !within(real, Path(dir, n)) {
				return Place{}, fmt.Sprintf("%q names a file outside your work folder", a)
			}
		}
	}
	at := Place{Dir: dir, Root: real}
	if argv[0] == "git" { // gh runs in an empty folder of its own (runner.Local)
		var rule string
		if at.Git, rule = gitRepo(real, dir); rule != "" {
			return Place{}, rule
		}
		if at.Git == "" && argv[0] == "git" && len(argv) > 1 && argv[1] != "clone" && argv[1] != "ls-remote" {
			return Place{}, "git " + argv[1] + " runs only in a repository you cloned into your work folder"
		}
	}
	return at, ""
}

// Names are the files an argument may name: itself, the part after each =, the value of a short
// option -fVALUE, each without a leading @.
func Names(a string) []string {
	names := []string{strings.TrimPrefix(a, "@")}
	for i, r := range a {
		if r == '=' {
			names = append(names, strings.TrimPrefix(a[i+1:], "@"))
		}
	}
	if len(a) > 2 && a[0] == '-' && a[1] != '-' {
		names = append(names, strings.TrimPrefix(a[2:], "@"))
	}
	return names
}

// Path is a name in folder dir, not cleaned: link/.. is the link's parent, as the system reads it.
func Path(dir, n string) string {
	if filepath.IsAbs(n) {
		return n
	}
	return dir + "/" + n
}

// Place is where the broker runs a worker's command: the folder, the run's work folder (Root), and
// the .git that gitRepo checked (Git), the only repository git is let use, links resolved in all.
type Place struct{ Dir, Root, Git string }

// within reports whether the file a name points at, or when it is not yet one the first folder on
// its path that exists (a command may make the folders between), is inside root, links and ..
// resolved as the system resolves them. A name with no existing folder but / is not a file (an API
// path, a resource id); a .. below a folder not yet made is refused.
func within(root, n string) bool {
	for missing := false; ; missing = true {
		if n = strings.TrimRight(n, "/"); n == "" {
			return missing
		}
		if _, err := os.Lstat(n); err == nil {
			r, err := filepath.EvalSymlinks(n)
			return err == nil && inside(root, r)
		}
		i := strings.LastIndex(n, "/")
		if n[i+1:] == ".." {
			return false
		}
		n = n[:i]
	}
}

func inside(root, p string) bool {
	return p == root || strings.HasPrefix(p, root+string(filepath.Separator))
}

// plainKey are the config keys a repository the broker runs git in may have: none runs a program
// or reaches another file. A key not on it (an alias, a hook path, a filter, an include) is refused.
var plainKey = regexp.MustCompile(`^(core\.(repositoryformatversion|filemode|bare|logallrefupdates|ignorecase|precomposeunicode|symlinks)|` +
	`extensions\.objectformat|user\.(name|email)|remote\..+\.(url|pushurl|fetch)|branch\..+\.(remote|merge))$`)

// gitRepo checks the repository git would find from dir, looking no higher than root: its .git is
// a folder inside root (not a link, not a file pointing elsewhere), it borrows no objects from
// elsewhere, its config holds plain keys only, and its remotes are on https://github.com/. It
// returns that .git ("" for none). A folder that is itself a bare repository is never one: the
// runner lets git use a bare repository only where GIT_DIR names it.
func gitRepo(root, dir string) (string, string) {
	for d := dir; inside(root, d); d = filepath.Dir(d) {
		g := filepath.Join(d, ".git")
		fi, err := os.Lstat(g)
		if err != nil {
			continue
		}
		if !fi.IsDir() {
			return "", "the repository's .git must be a folder inside your work folder"
		}
		for _, f := range []string{"objects/info/alternates", "commondir"} {
			if _, err := os.Lstat(filepath.Join(g, f)); err == nil {
				return "", "the repository borrows from outside your work folder (.git/" + f + ")"
			}
		}
		cmd := exec.Command("git", "config", "--file", filepath.Join(g, "config"), "--no-includes", "--null", "--list")
		cmd.Env = []string{"GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=" + os.DevNull, "PATH=" + os.Getenv("PATH")}
		out, err := cmd.Output()
		if err != nil {
			return "", "the repository's config could not be read"
		}
		for _, e := range bytes.Split(bytes.TrimSuffix(out, []byte{0}), []byte{0}) {
			k, v, _ := strings.Cut(string(e), "\n")
			if !plainKey.MatchString(strings.ToLower(k)) {
				return "", fmt.Sprintf("the repository's config has %s: the broker runs git only where config holds plain keys", k)
			}
			if strings.HasSuffix(k, "url") && !strings.HasPrefix(v, "https://github.com/") {
				return "", fmt.Sprintf("%s is %s: git reaches https://github.com/ only", k, v)
			}
		}
		return g, ""
	}
	return "", ""
}

// OpenUp makes everything in a work folder writable by all after a command, so the agent (another
// uid) can change what the command wrote. os.Root keeps it inside the folder whatever links the
// agent made.
func OpenUp(root string) {
	r, err := os.OpenRoot(root)
	if err != nil {
		return
	}
	defer r.Close()
	fs.WalkDir(r.FS(), ".", func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.Type()&fs.ModeSymlink != 0 {
			return nil
		}
		if info, err := d.Info(); err == nil {
			r.Chmod(p, info.Mode().Perm()|0o666|map[bool]fs.FileMode{true: 0o111}[d.IsDir()])
		}
		return nil
	})
}

// RunFolder is the name of a run's folder for use (its work folder, its run folder): the run, then
// a digest of its token, so only the run, its runner and the core can name it.
func RunFolder(run, token, use string) string {
	sum := sha256.Sum256([]byte("pw-folder\x00" + use + "\x00" + token))
	return run + "." + hex.EncodeToString(sum[:16])
}
