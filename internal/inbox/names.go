package inbox

// Semantic ids: what the overseer reads and types. A Thread's id says what it is about (th-<repo>-<n>
// for a pull request or an issue, th-<watch>-<what> for a watch's finding, th-<title> otherwise);
// an inbox row's says what it asks and about what (merge-<repo>-<n>, approve-watch-<name>,
// direction-<thread>). Both are lowercase, at most MaxName characters before a collision suffix
// (-2, -3, ...), deterministic from what they name.

import (
	"context"
	"fmt"
	"regexp"
	"strings"
)

// MaxName is the longest name an id carries before its prefix and collision suffix.
const MaxName = 32

var (
	reNotSlug = regexp.MustCompile(`[^a-z0-9]+`)
	reGitHub  = regexp.MustCompile(`github\.com/([^/\s]+)/([^/\s]+)/(?:pull|issues)/(\d+)`)
	// generic words a repository's name is shortened by: they say nothing about which one it is
	generic = map[string]bool{"k8s": true, "app": true, "apps": true, "config": true, "configs": true,
		"configuration": true, "configurations": true, "service": true, "services": true, "repo": true}
)

// Slug is s lowercased, every run of other characters a dash, cut at max on a word boundary.
func Slug(s string, max int) string {
	s = strings.Trim(reNotSlug.ReplaceAllString(strings.ToLower(s), "-"), "-")
	if len(s) <= max {
		return s
	}
	cut := s[max] == '-' // the cut falls between two words
	s = s[:max]
	if i := strings.LastIndexByte(s, '-'); !cut && i > max/2 {
		s = s[:i]
	}
	return strings.Trim(s, "-")
}

// RepoShort is a repository's name without the words that do not tell it apart: one or two
// letters, generic ones, and those its owner's name starts with ("acme/acme-x-billing" is billing).
func RepoShort(owner, repo string) string {
	owner = strings.ToLower(owner)
	var keep []string
	for _, w := range strings.Split(reNotSlug.ReplaceAllString(strings.ToLower(repo), "-"), "-") {
		if len(w) > 1 && !generic[w] && !strings.HasPrefix(owner, w) {
			keep = append(keep, w)
		}
	}
	if len(keep) == 0 {
		return Slug(repo, MaxName)
	}
	return Slug(strings.Join(keep, "-"), MaxName)
}

// ThreadName is the name in a Thread's id (th-<name>): the repository and number of the pull
// request or issue its key or title points to, else the watch and the title, else the title.
func ThreadName(key, title, watch string) string {
	for _, s := range []string{key, title} {
		if m := reGitHub.FindStringSubmatch(s); m != nil {
			return RepoShort(m[1], m[2]) + "-" + m[3]
		}
	}
	name := Slug(title, MaxName)
	if watch != "" {
		name = Slug(watch+"-"+title, MaxName)
	}
	if name == "" {
		name = "thread"
	}
	if name == "health" || strings.HasPrefix(name, "w-") || strings.HasPrefix(name, "j-") {
		name = "t-" + name // th-health, th-w-<watch> and th-j-<job> are the town's own
	}
	return name
}

// verbs: the word an inbox id opens with, by kind.
var verbs = map[string]string{Approval: "approve", Merge: "merge", Direction: "direction", "tell": "tell"}

// RowName is the base of an inbox row's id: its kind's word and what it is about. A definition's
// approval names the definition, a power change its number, a refused call the call, a tell its
// task; every other row its Thread (thread, the Thread's id).
func RowName(kind, subject, thread string) string {
	sk, sid, _ := strings.Cut(subject, ":")
	name := strings.TrimPrefix(thread, "th-")
	switch sk {
	case "def":
		name, _, _ = strings.Cut(sid, "@")
	case "config":
		name = "power-" + sid
	case "call":
		name = "call-" + sid
	case "task":
		if kind == "tell" {
			name = sid
		}
	}
	return verbs[kind] + "-" + Slug(name, MaxName)
}

// Free is base, or base-<n> with the smallest n from 2 that table (town.inbox or town.threads)
// does not hold as an id yet.
func Free(ctx context.Context, q Q, table, base string) (string, error) {
	rows, err := q.Query(ctx, `select id from `+table+` where id = $1 or id ~ ('^' || $1 || '-[0-9]+$')`, base)
	if err != nil {
		return "", err
	}
	have := map[string]bool{}
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			rows.Close()
			return "", err
		}
		have[id] = true
	}
	rows.Close()
	if !have[base] {
		return base, nil
	}
	for n := 2; ; n++ {
		if id := fmt.Sprintf("%s-%d", base, n); !have[id] {
			return id, nil
		}
	}
}

// ThreadID is a free id for a new Thread: th-<ThreadName>, with a collision suffix.
func ThreadID(ctx context.Context, q Q, key, title, watch string) (string, error) {
	return Free(ctx, q, "town.threads", "th-"+ThreadName(key, title, watch))
}
