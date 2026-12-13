package know

// The knowledge folder: one file per node, a git repository of its own, written only by the core.
// Postgres holds the index of the files (docs/design/knowledge.md).

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/asitha-w/pw-town/internal/api/client"
)

// Repo is the knowledge folder of a town. One Repo per folder: its lock makes the core the one writer.
type Repo struct {
	Dir      string
	mu       sync.Mutex
	seen     map[string]seenFile // path -> what the last pick-up read
	problems map[string]string   // path -> why it does not validate
	held     map[string]bool     // node ids whose file holds an edit that does not validate
}

type seenFile struct {
	mod  time.Time
	size int64
	hash string
}

// Who wrote: the writer the owner rules know (human, producer:<name>), and for the commit message
// what asked (session, hand edit, a run, a watch run) and the Work.
type Who struct{ Writer, Via, Run, Work string }

func (w Who) trailers() string {
	s := "Writer: " + w.Writer
	if w.Via != "" {
		s += " (" + w.Via + ")"
	}
	if w.Run != "" {
		s += "\nRun: " + w.Run
	}
	if w.Work != "" {
		s += "\nWork: " + w.Work
	}
	return s
}

// HandEdit is a person's edit of a file, or a git pull: a write by the operator.
var HandEdit = Who{Writer: Human, Via: "hand edit"}

// OpenRepo makes dir a git repository when it is not one. It refuses a folder without one while
// the index holds nodes: that town's knowledge is still only in the database and has to move
// first (scripts/move-knowledge.sh).
// dir may be a link (the core's town folder links knowledge to its mount): Dir is where it points,
// because a walk does not descend a root that is a link, and a scan that sees no file would take
// every node of the index as deleted.
func OpenRepo(ctx context.Context, pool *pgxpool.Pool, dir string) (*Repo, error) {
	if real, err := filepath.EvalSymlinks(dir); err == nil {
		dir = real
	}
	r := &Repo{Dir: dir, seen: map[string]seenFile{}, problems: map[string]string{}, held: map[string]bool{}}
	if _, err := os.Stat(filepath.Join(dir, ".git")); err == nil {
		return r, nil
	}
	var n int
	if err := pool.QueryRow(ctx, `select count(*) from knowledge.nodes`).Scan(&n); err != nil {
		return nil, err
	}
	if n > 0 {
		return nil, fmt.Errorf("knowledge: %s is not a git repository and the database holds %d nodes: move them to files first (scripts/move-knowledge.sh)", dir, n)
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, err
	}
	_, err := r.git("init", "-q", "-b", "main")
	return r, err
}

// GitTimeout bounds one git command: a write holds the knowledge lock and a transaction across it.
var GitTimeout = time.Minute

func (r *Repo) git(args ...string) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), GitTimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, "git", append([]string{"-C", r.Dir, "-c", "safe.directory=*", "-c", "core.hooksPath=/dev/null", "-c", "core.fsmonitor=false",
		"-c", "commit.gpgsign=false", "-c", "user.name=pw town", "-c", "user.email=town@pw.invalid"}, args...)...)
	cmd.Env = append(os.Environ(), "GIT_TERMINAL_PROMPT=0", "GIT_CONFIG_NOSYSTEM=1")
	cmd.WaitDelay = time.Second // a child that keeps git's pipes open does not hold the cut
	var out, errb bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errb
	if err := cmd.Run(); err != nil {
		return "", fmt.Errorf("git %s: %v: %s", args[0], err, strings.TrimSpace(errb.String()))
	}
	return out.String(), nil
}

// commit commits exactly paths (relative to Dir) as one commit, when git sees a change in them.
// A file the operator deleted with git (git rm, a commit of theirs, a pull) is in neither the folder
// nor git's index: git add refuses its path, so only paths git or the folder still has are added,
// and only what is then staged is committed.
func (r *Repo) commit(what string, who Who, paths []string) error {
	var add []string
	for _, p := range paths {
		if _, err := os.Lstat(filepath.Join(r.Dir, p)); err == nil {
			add = append(add, p)
		} else if _, err := r.git("ls-files", "--error-unmatch", "--", p); err == nil {
			add = append(add, p)
		}
	}
	if len(add) > 0 {
		if _, err := r.git(append([]string{"add", "-A", "--"}, add...)...); err != nil {
			return err
		}
	}
	if len(paths) == 0 {
		return nil
	}
	out, err := r.git(append([]string{"diff", "--cached", "--name-only", "-z", "--"}, paths...)...)
	if err != nil {
		return err
	}
	staged := strings.FieldsFunc(out, func(c rune) bool { return c == 0 })
	if len(staged) == 0 {
		return nil // nothing to commit
	}
	_, err = r.git(append([]string{"commit", "-q", "-m", what + "\n\n" + who.trailers(), "--"}, staged...)...)
	return err
}

func pathOf(id string) string { return filepath.FromSlash(id) + ".md" }

// Write is every write to knowledge: hand edits are picked up first; f runs in one transaction;
// each node it touched (its updated_at is the transaction's) is rendered to its file; the files are
// one commit naming who and what; then the transaction commits. A node whose file holds an edit
// that does not validate is never overwritten: the write is ErrConflict.
func (r *Repo) Write(ctx context.Context, pool *pgxpool.Pool, who Who, what string, f func(tx pgx.Tx) error) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if _, err := r.pickUp(ctx, pool, false); err != nil {
		return err
	}
	tx, err := pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	if err := f(tx); err != nil {
		return err
	}
	rows, _ := tx.Query(ctx, `select id from knowledge.nodes where updated_at = now() order by id`)
	ids, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return err
	}
	var paths []string
	old := map[string][]byte{}
	restore := func() {
		for _, p := range paths {
			if b, ok := old[p]; ok {
				os.WriteFile(filepath.Join(r.Dir, p), b, 0o644)
			} else {
				os.Remove(filepath.Join(r.Dir, p))
			}
		}
	}
	for _, id := range ids {
		if r.held[id] {
			restore()
			return fmt.Errorf("%w: %s has a hand edit that does not validate (pw know check); fix the file first", ErrConflict, id)
		}
		b, err := renderNode(ctx, tx, id)
		if err != nil {
			restore()
			return err
		}
		p := pathOf(id)
		if cur, err := os.ReadFile(filepath.Join(r.Dir, p)); err == nil {
			old[p] = cur
		}
		paths = append(paths, p)
		if err := writeFile(filepath.Join(r.Dir, p), b); err != nil {
			restore()
			return err
		}
		h := hashOf(b)
		r.seen[p] = statSeen(filepath.Join(r.Dir, p), h)
		if _, err := tx.Exec(ctx, `update knowledge.nodes set hash = $2 where id = $1`, id, h); err != nil {
			restore()
			return err
		}
	}
	if err := r.commit(what, who, paths); err != nil {
		restore()
		r.git(append([]string{"reset", "-q", "--"}, paths...)...)
		return err
	}
	return tx.Commit(ctx)
}

func writeFile(p string, b []byte) error {
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		return err
	}
	tmp := p + ".tmp"
	if err := os.WriteFile(tmp, b, 0o644); err != nil {
		return err
	}
	return os.Rename(tmp, p)
}

func hashOf(b []byte) string {
	s := sha256.Sum256(b)
	return hex.EncodeToString(s[:])
}

func statSeen(p, hash string) seenFile {
	fi, err := os.Stat(p)
	if err != nil {
		return seenFile{}
	}
	return seenFile{fi.ModTime(), fi.Size(), hash}
}

// renderNode is a node's file as the index holds it.
func renderNode(ctx context.Context, q DB, id string) ([]byte, error) {
	f := &File{ID: id}
	if err := q.QueryRow(ctx, `select type, title, coalesce(state, ''), fields from knowledge.nodes where id = $1`, id).
		Scan(&f.Type, &f.Title, &f.State, &f.Fields); err != nil {
		return nil, fmt.Errorf("render %s: %w", id, err)
	}
	rows, _ := q.Query(ctx, `select section, at, text, coalesce(ref, ''), by, coalesce(key, '') from knowledge.entries
		where node_id = $1 order by at, id`, id)
	var e Entry
	var at time.Time
	if _, err := pgx.ForEachRow(rows, []any{&e.Section, &at, &e.Text, &e.Ref, &e.By, &e.Key}, func() error {
		t := at
		e.At = &t
		f.Entries = append(f.Entries, e)
		return nil
	}); err != nil {
		return nil, fmt.Errorf("render %s: %w", id, err)
	}
	titles := map[string]string{}
	rows, _ = q.Query(ctx, `select e.rel, e.dst, e.by, n.title from knowledge.edges e join knowledge.nodes n on n.id = e.dst
		where e.src = $1 order by e.rel, e.at, e.dst`, id)
	var ed client.KnowEdge
	var title string
	if _, err := pgx.ForEachRow(rows, []any{&ed.Rel, &ed.Dst, &ed.By, &title}, func() error {
		f.Edges, titles[ed.Dst] = append(f.Edges, ed), title
		return nil
	}); err != nil {
		return nil, fmt.Errorf("render %s: %w", id, err)
	}
	if f.Type == "playbook" {
		v := PlaybookVersion(f.Title, f.State, f.Fields)
		if at, err := ReviewedAt(ctx, q, id, v); err != nil {
			return nil, err
		} else if at != nil {
			f.Reviewed = v + " " + at.UTC().Format(stamp)
		}
	}
	return Render(f, titles), nil
}

// Problems are the files that do not validate, and why, as the last pick-up found them.
func (r *Repo) Problems() []client.KnowProblem {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := []client.KnowProblem{}
	for _, p := range slices.Sorted(maps.Keys(r.problems)) {
		out = append(out, client.KnowProblem{Path: filepath.ToSlash(p), Why: r.problems[p]})
	}
	return out
}

// PickUp reads in the files that changed since the index last read them (a hand edit, a git
// pull): pw know check, every minute and at start.
func (r *Repo) PickUp(ctx context.Context, pool *pgxpool.Pool) (client.KnowIndex, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.pickUp(ctx, pool, false)
}

// Rebuild deletes the index of the files and reads every file back in one transaction; the
// reviews and the types are not touched (pw know rebuild).
func (r *Repo) Rebuild(ctx context.Context, pool *pgxpool.Pool) (client.KnowIndex, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.pickUp(ctx, pool, true)
}

// scanned is one node file on disk.
type scanned struct {
	id, path, hash string
	b              []byte
}

// scan lists the node files, <type>/<slug>.md; another file under a type folder is a problem.
func (r *Repo) scan(problems map[string]string) (map[string]scanned, error) {
	out := map[string]scanned{}
	err := filepath.WalkDir(r.Dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(r.Dir, p)
		depth := strings.Count(filepath.ToSlash(rel), "/")
		switch {
		case d.IsDir() && strings.HasPrefix(d.Name(), ".") && p != r.Dir, d.IsDir() && depth > 0:
			return filepath.SkipDir
		case d.IsDir() || depth == 0 || strings.HasPrefix(d.Name(), "."):
			return nil
		case filepath.Ext(p) != ".md":
			if !strings.HasSuffix(p, ".md.tmp") {
				problems[rel] = "not a node file: a node is <type>/<slug>.md"
			}
			return nil
		}
		fi, err := d.Info()
		if err != nil {
			return err
		}
		s := scanned{id: filepath.ToSlash(strings.TrimSuffix(rel, ".md")), path: rel}
		if old, ok := r.seen[rel]; ok && old.mod.Equal(fi.ModTime()) && old.size == fi.Size() {
			s.hash = old.hash
		} else {
			if s.b, err = os.ReadFile(p); err != nil {
				return err
			}
			s.hash = hashOf(s.b)
			r.seen[rel] = seenFile{fi.ModTime(), fi.Size(), s.hash}
		}
		out[s.id] = s
		return nil
	})
	return out, err
}

// checked is a file that validated, ready to index.
type checked struct {
	scanned
	f *File
}

// pickUp is PickUp, or Rebuild when full, under the lock. A file that changed is validated: it
// parses, its folder is its type, its fields meet the type, its links point at nodes that have a
// file, and nothing in it looks like a token. A valid one is indexed and committed if git lacks it;
// an invalid one is left as it is, its node keeps its last good form, and it is a problem until
// fixed. A deleted file removes its node, unless another file links to it.
func (r *Repo) pickUp(ctx context.Context, pool *pgxpool.Pool, full bool) (client.KnowIndex, error) {
	out := client.KnowIndex{Nodes: map[string]int{}}
	problems := map[string]string{}
	files, err := r.scan(problems)
	if err != nil {
		return out, err
	}
	rows, _ := pool.Query(ctx, `select id, hash from knowledge.nodes`)
	indexed := map[string]string{}
	var id, hash string
	if _, err := pgx.ForEachRow(rows, []any{&id, &hash}, func() error { indexed[id] = hash; return nil }); err != nil {
		return out, err
	}
	// a node only the index has (never read from a file nor written to one) is written out, never lost
	for _, id := range slices.Sorted(maps.Keys(indexed)) {
		if _, ok := files[id]; ok || indexed[id] != "" {
			continue
		}
		s, err := r.writeOut(ctx, pool, id)
		if err != nil {
			return out, err
		}
		files[id], indexed[id] = s, s.hash
	}
	if full {
		indexed = map[string]string{}
	}
	var changed []*checked
	types := map[string]*Type{}
	held := map[string]bool{}
	for _, id := range slices.Sorted(maps.Keys(files)) {
		s := files[id]
		if !full && indexed[id] == s.hash {
			continue
		}
		if s.b == nil {
			if s.b, err = os.ReadFile(filepath.Join(r.Dir, s.path)); err != nil {
				return out, err
			}
		}
		f, err := checkFile(ctx, pool, types, s)
		if err != nil {
			problems[s.path], held[id] = strings.TrimPrefix(err.Error(), ErrInvalid.Error()+": "), true
			continue
		}
		changed = append(changed, &checked{s, f})
	}
	// a link must point at a node with a good file, indexed or read in now; a file dropped can break another's link
	good := map[string]bool{}
	for id := range indexed {
		_, ok := files[id]
		good[id] = ok
	}
	for _, c := range changed {
		good[c.id] = true
	}
	for again := true; again; {
		again = false
		for i, c := range changed {
			if c == nil {
				continue
			}
			for _, e := range c.f.Edges {
				if c != nil && !good[e.Dst] {
					problems[c.path] = fmt.Sprintf("links %s %s, which has no good file", e.Rel, e.Dst)
					_, was := indexed[c.id]
					held[c.id], good[c.id], changed[i], c, again = true, was, nil, nil, true
				}
			}
		}
	}
	var gone []string
	for _, id := range slices.Sorted(maps.Keys(indexed)) {
		if _, ok := files[id]; !ok {
			gone = append(gone, id)
		}
	}
	tx, err := pool.Begin(ctx)
	if err != nil {
		return out, err
	}
	defer tx.Rollback(ctx)
	var paths []string
	for _, id := range gone {
		var from string
		tx.QueryRow(ctx, `select coalesce(min(src), '') from knowledge.edges where dst = $1 and src <> all($2)`, id, gone).Scan(&from)
		if _, ok := files[from]; ok {
			problems[pathOf(id)] = "deleted, but " + from + " links to it: remove the link first"
			continue
		}
		if _, err := tx.Exec(ctx, `delete from knowledge.nodes where id = $1`, id); err != nil {
			return out, err
		}
		paths = append(paths, pathOf(id))
	}
	if full {
		if _, err := tx.Exec(ctx, `delete from knowledge.nodes`); err != nil {
			return out, err
		}
	}
	hist := map[string]history{}
	if full {
		if hist, err = r.history(); err != nil {
			return out, err
		}
	}
	// each node, then its links once every node is in, in a savepoint each: one that the index
	// refuses (a key another file has) is a problem, not a failed pick-up
	for pass := range 2 {
		for i, c := range changed {
			if c == nil {
				continue
			}
			sp, err := tx.Begin(ctx)
			if err != nil {
				return out, err
			}
			if pass == 0 {
				err = indexNode(ctx, sp, c, hist[c.path])
			}
			for _, e := range c.f.Edges {
				if err == nil && pass == 1 {
					_, err = sp.Exec(ctx, `insert into knowledge.edges (src, rel, dst, by, at) values ($1, $2, $3, $4, clock_timestamp())
						on conflict do nothing`, e.Src, e.Rel, e.Dst, cmpOr(e.By, Human))
				}
			}
			if err != nil {
				sp.Rollback(ctx)
				problems[c.path], held[c.id], changed[i] = strings.TrimPrefix(err.Error(), ErrInvalid.Error()+": "), true, nil
				continue
			}
			if err := sp.Commit(ctx); err != nil {
				return out, err
			}
			if pass == 1 {
				paths = append(paths, c.path)
			}
		}
	}
	if len(paths) > 0 && !full {
		// in the same lock: the next write's pick-up sees these committed
		if err := r.commit("hand edit: "+strings.Join(paths, ", "), HandEdit, paths); err != nil {
			return out, err
		}
	}
	if err := tx.QueryRow(ctx, `select (select count(*) from knowledge.entries), (select count(*) from knowledge.edges)`).Scan(&out.Entries, &out.Edges); err != nil {
		return out, err
	}
	rows, _ = tx.Query(ctx, `select type, count(*) from knowledge.nodes group by 1`)
	var typ string
	var n int
	if _, err := pgx.ForEachRow(rows, []any{&typ, &n}, func() error { out.Nodes[typ] = n; return nil }); err != nil {
		return out, err
	}
	if err := tx.Commit(ctx); err != nil {
		return out, err
	}
	out.Read = len(paths)
	r.problems, r.held = problems, held
	return out, nil
}

// writeOut renders the node id from the index to its file and commits it as written by its last writer.
func (r *Repo) writeOut(ctx context.Context, pool *pgxpool.Pool, id string) (scanned, error) {
	s := scanned{id: id, path: pathOf(id)}
	var by string
	if err := pool.QueryRow(ctx, `select updated_by from knowledge.nodes where id = $1`, id).Scan(&by); err != nil {
		return s, err
	}
	b, err := renderNode(ctx, pool, id)
	if err == nil {
		err = writeFile(filepath.Join(r.Dir, s.path), b)
	}
	if err != nil {
		return s, err
	}
	s.b, s.hash = b, hashOf(b)
	r.seen[s.path] = statSeen(filepath.Join(r.Dir, s.path), s.hash)
	if _, err := pool.Exec(ctx, `update knowledge.nodes set hash = $2 where id = $1`, id, s.hash); err != nil {
		return s, err
	}
	return s, r.commit("written out from the index: "+id, Who{Writer: by, Via: "index"}, []string{s.path})
}

// checkFile parses and validates one file. Owners are not checked: a hand edit is the operator's.
func checkFile(ctx context.Context, q DB, types map[string]*Type, s scanned) (*File, error) {
	_, slug := filepath.Split(s.id)
	f, err := ParseNode(slug, s.b)
	if err != nil {
		return nil, err
	}
	if f.ID != s.id {
		return nil, fmt.Errorf("%w: its type is %s, so it belongs in %s", ErrInvalid, f.Type, pathOf(f.ID))
	}
	if Masked(string(s.b)) != string(s.b) {
		return nil, fmt.Errorf("%w: something in it looks like a token; a secret never goes into knowledge", ErrInvalid)
	}
	if strings.TrimSpace(f.Title) == "" || len(f.State) > 300 {
		return nil, fmt.Errorf("%w: it needs a title, and a state of at most 300 characters", ErrInvalid)
	}
	t := types[f.Type]
	if t == nil {
		if t, err = GetType(ctx, q, f.Type); err != nil {
			return nil, fmt.Errorf("%w: %v", ErrInvalid, err)
		}
		types[f.Type] = t
	}
	for k := range f.Fields {
		if _, ok := t.Owners[k]; !ok || slices.Contains(outside, k) {
			return nil, fmt.Errorf("%w: type %s has no field %q", ErrInvalid, t.Name, k)
		}
	}
	sch, err := compile(t)
	if err == nil {
		err = sch.Validate(map[string]any(jsonish(f.Fields).(map[string]any)))
	}
	if err != nil {
		return nil, fmt.Errorf("%w: %s fields: %s", ErrInvalid, t.Name, strings.Join(strings.Fields(err.Error()), " "))
	}
	for _, e := range f.Edges {
		dt, _, _ := strings.Cut(e.Dst, "/")
		if rel, ok := t.Relations[e.Rel]; !ok || !slices.Contains(rel.To, dt) || e.Dst == f.ID {
			return nil, fmt.Errorf("%w: a %s does not link %s %s", ErrInvalid, t.Name, e.Rel, e.Dst)
		}
	}
	return f, nil
}

// jsonish is a value parsed from YAML as JSON would have it: the schema validator wants float64 or
// json.Number, not int.
func jsonish(v any) any {
	switch x := v.(type) {
	case int:
		return float64(x)
	case []any:
		out := make([]any, len(x))
		for i, e := range x {
			out[i] = jsonish(e)
		}
		return out
	case map[string]any:
		out := make(map[string]any, len(x))
		for k, e := range x {
			out[k] = jsonish(e)
		}
		return out
	}
	return v
}

// history is what git says of one file: when it last changed and by whom, when it was made, and
// how many commits touched it.
type history struct {
	updated, created time.Time
	by               string
	commits          int
}

// history reads the whole log once: a rebuild takes each node's change times and writer from it.
func (r *Repo) history() (map[string]history, error) {
	out, err := r.git("log", "--format=@@%ct %(trailers:key=Writer,valueonly,separator=%x20)", "--name-only")
	if err != nil {
		if strings.Contains(err.Error(), "does not have any commits") {
			return map[string]history{}, nil
		}
		return nil, err
	}
	hs := map[string]history{}
	var at time.Time
	var by string
	for _, l := range strings.Split(out, "\n") {
		if c, ok := strings.CutPrefix(l, "@@"); ok {
			sec, w, _ := strings.Cut(c, " ")
			n, _ := strconv.ParseInt(sec, 10, 64)
			at, by = time.Unix(n, 0), strings.Fields(cmpOr(w, Human))[0]
			continue
		}
		if l = strings.TrimSpace(l); l == "" {
			continue
		}
		p := filepath.FromSlash(l)
		h, ok := hs[p]
		if !ok {
			h.updated, h.by = at, by
		}
		h.created, h.commits = at, h.commits+1
		hs[p] = h
	}
	return hs, nil
}

// indexNode puts one file's node into the index, its entries and its out-links replaced; the
// links are added once every node is in. A line without a date takes the line before it, else
// the node's first commit.
func indexNode(ctx context.Context, tx pgx.Tx, c *checked, h history) error {
	f := c.f
	if h.commits == 0 {
		h = history{updated: time.Now(), created: time.Now(), by: Human, commits: 1}
	}
	var was client.KnowNode
	if tx.QueryRow(ctx, `select title, coalesce(state, ''), fields from knowledge.nodes where id = $1`, f.ID).Scan(&was.Title, &was.State, &was.Fields) == nil {
		after := PlaybookVersion(f.Title, f.State, jsonish(f.Fields).(map[string]any))
		if err := moved(ctx, tx, f.Type, f.ID, PlaybookVersion(was.Title, was.State, was.Fields), after); err != nil {
			return err
		}
	}
	if _, err := tx.Exec(ctx, `insert into knowledge.nodes (id, type, title, state, fields, hash, version, updated_by, created_at, updated_at)
		values ($1, $2, $3, nullif($4, ''), $5, $6, $7, $8, $9, $10)
		on conflict (id) do update set type = $2, title = $3, state = nullif($4, ''), fields = $5, hash = $6,
			version = knowledge.nodes.version + 1, updated_by = 'human', updated_at = now()`,
		f.ID, f.Type, f.Title, f.State, jsonish(f.Fields), c.hash, h.commits, h.by, h.created, h.updated); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `delete from knowledge.entries where node_id = $1`, f.ID); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `delete from knowledge.edges where src = $1`, f.ID); err != nil {
		return err
	}
	var created time.Time
	if err := tx.QueryRow(ctx, `select created_at from knowledge.nodes where id = $1`, f.ID).Scan(&created); err != nil {
		return err
	}
	prev := map[string]time.Time{}
	for _, e := range f.Entries {
		at := cmpTime(e.At, prev[e.Section], created)
		prev[e.Section] = at
		if _, err := tx.Exec(ctx, `insert into knowledge.entries (node_id, section, at, text, ref, by, key)
			values ($1, $2, date_trunc('second', $3::timestamptz), $4, nullif($5, ''), $6, nullif($7, ''))`,
			f.ID, e.Section, at, e.Text, e.Ref, cmpOr(e.By, Human), e.Key); err != nil {
			if strings.Contains(err.Error(), "entries_key_key") {
				return fmt.Errorf("%w: the key %s is on another line already", ErrInvalid, e.Key)
			}
			return fmt.Errorf("%w: %v", ErrInvalid, err)
		}
	}
	return nil
}

func cmpTime(at *time.Time, prev, created time.Time) time.Time {
	switch {
	case at != nil:
		return *at
	case !prev.IsZero():
		return prev
	}
	return created
}
