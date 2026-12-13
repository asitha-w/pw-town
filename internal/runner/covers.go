package runner

// What the overseer's leave covers: the runner reads it when the change is refused (the worker's
// folder exists only while its step runs) and again before the change runs under the leave.

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/asitha-w/pw-town/internal/flow"
	"github.com/asitha-w/pw-town/internal/town"
)

// Covers is what a command acts on in its work folder, by content, so the same work made again in a
// later step's folder is the same: each file an argument names, or in a folder it names (but .git),
// by its path in the work folder, sha256 and text when short; and for git push the trees of the
// commits it pushes that no remote has.
func Covers(at town.Place, argv []string) []flow.Cover {
	var out []flow.Cover
	for _, a := range argv[1:] {
		for _, n := range town.Names(a) {
			p, err := filepath.EvalSymlinks(town.Path(at.Dir, n))
			if err != nil {
				continue
			}
			filepath.WalkDir(p, func(f string, d fs.DirEntry, err error) error {
				if err == nil && d.IsDir() && d.Name() == ".git" {
					return fs.SkipDir
				} else if fi, ierr := d.Info(); err == nil && ierr == nil && d.Type().IsRegular() {
					c := flow.Cover{Name: strings.TrimPrefix(f, at.Root+"/"), Text: "too large to cover"} // no sha: never the same
					if b, rerr := readUpTo(f, fi.Size()); rerr == nil {
						c = cover(c.Name, b, "")
					}
					out = append(out, c)
				}
				return nil
			})
		}
	}
	if len(argv) > 1 && argv[0] == "git" && argv[1] == "push" && at.Git != "" {
		var pos, refs []string
		for _, a := range argv[2:] {
			if a == "--tags" {
				refs = append(refs, a)
			} else if !strings.HasPrefix(a, "-") {
				pos = append(pos, strings.SplitN(a, ":", 2)[0])
			}
		}
		if len(pos) < 2 { // no refspec: git pushes the current branch
			pos = []string{"", "HEAD"}
		}
		for _, ref := range append(refs, pos[1:]...) {
			cmd := exec.Command("git", "log", "--reverse", "--format=%T", ref, "--not", "--remotes")
			cmd.Dir, cmd.Env = at.Dir, append(BaseEnv(), gitEnv(at)...)
			b, err := cmd.Output()
			c := cover("commits pushed from "+ref, b, fmt.Sprintf("%d commits, trees %s", len(strings.Fields(string(b))), strings.Join(strings.Fields(string(b)), " ")))
			if err != nil {
				c.Sha, c.Text = "", "git cannot read "+ref
			}
			out = append(out, c)
		}
	}
	slices.SortFunc(out, func(a, b flow.Cover) int { return strings.Compare(a.Name, b.Name) })
	return slices.CompactFunc(out, func(a, b flow.Cover) bool { return a.Name == b.Name })
}

// readUpTo reads a file of at most 64 MiB whole.
func readUpTo(f string, size int64) ([]byte, error) {
	if size > 64<<20 {
		return nil, fs.ErrInvalid
	}
	return os.ReadFile(f)
}

// cover is one thing by content: its sha256, and text the overseer reads (a short text file's own).
func cover(name string, b []byte, text string) flow.Cover {
	sum := sha256.Sum256(b)
	if text == "" && len(b) <= 1<<10 && utf8.Valid(b) && !slices.Contains(b, 0) {
		text = string(b)
	}
	return flow.Cover{Name: name, Sha: hex.EncodeToString(sum[:]), Text: text}
}

// differ names what is not the same between two covers: a file or commits changed, added or gone.
func differ(was, now []flow.Cover) string {
	seen, diff := map[string]string{}, []string{}
	for _, c := range was {
		seen[c.Name] = c.Sha
	}
	for _, c := range now {
		if sha, ok := seen[c.Name]; !ok || sha != c.Sha || sha == "" {
			diff = append(diff, c.Name)
		}
		delete(seen, c.Name)
	}
	return strings.Join(append(diff, slices.Sorted(maps.Keys(seen))...), ", ")
}
