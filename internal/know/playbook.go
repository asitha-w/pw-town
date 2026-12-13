package know

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"regexp"
	"strings"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/asitha-w/pw-town/internal/api/client"
)

// Mayor is the writer of what the Mayor learns: playbooks it writes, changes and reports on.
const Mayor = "producer:mayor"

var playbookID = regexp.MustCompile(`^playbook/[a-z0-9][a-z0-9-]{1,60}$`)

// playbookText are the fields that are a playbook's text, beside its title and state: a change to
// any of them is a new version.
var playbookText = []string{"when", "goal", "steps", "limits", "cause", "body"}

// PlaybookVersion is the version of a playbook as written: a hash of its title, state and text
// fields. It is computed, never stored, so no writer sets it; the level a playbook has earned is
// bound to it (docs/design/levels.md).
func PlaybookVersion(title, state string, fields map[string]any) string {
	c := map[string]any{"title": title, "state": state}
	for _, k := range playbookText {
		if v, ok := fields[k]; ok {
			c[k] = v
		}
	}
	b, _ := json.Marshal(c) // keys sorted
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:6])
}

// reviewRule keeps a playbook's reviewed to its version, inside an Update: a write that changes
// the version sets reviewed false unless it sets reviewed itself; the operator marking a version
// reviewed gets a log line keyed by the version, which says when.
func reviewRule(ctx context.Context, tx DB, before *client.KnowNode, after *client.KnowNode, setsReviewed bool) error {
	if before.Type != "playbook" {
		return nil
	}
	v := PlaybookVersion(after.Title, after.State, after.Fields)
	if v != PlaybookVersion(before.Title, before.State, before.Fields) && !setsReviewed {
		after.Fields["reviewed"] = false
	}
	if r, _ := after.Fields["reviewed"].(bool); !r || !setsReviewed {
		return nil
	}
	_, err := tx.Exec(ctx, `INSERT INTO knowledge.entries (node_id, section, text, by, key) VALUES ($1, 'log', $2, $3, $4)
		ON CONFLICT (key) DO NOTHING`, after.ID, "reviewed version "+v, Human, "reviewed:"+after.ID+":"+v)
	return err
}

// Learned is what a Mayor's answer says about a playbook: the one it used and whether it held, or
// one it writes or changes from what the Work found.
type Learned struct {
	Playbook string         // playbook/<slug>
	Worked   *bool          // a playbook that was used: did it hold
	Note     string         // one line for the playbook's log
	Title    string         // a new playbook: the job
	Summary  string         // the job in one sentence (the node's state)
	Fields   map[string]any // when, goal, steps, limits, cause, aliases: what to write
}

// PlaybookText is a playbook as the Mayor reads it: every field in a fixed order, the steps one
// block each. A field the type gains later is printed after the known ones.
func PlaybookText(n *client.KnowNode) string {
	var b strings.Builder
	reviewed, _ := n.Fields["reviewed"].(bool)
	fmt.Fprintf(&b, "%s: %s", n.ID, n.Title)
	if !reviewed {
		b.WriteString(" (written by the Mayor, not yet read by the overseer)")
	}
	b.WriteString("\n")
	if n.State != "" {
		fmt.Fprintf(&b, "In one sentence: %s\n", n.State)
	}
	text := func(label, key string) {
		if s, _ := n.Fields[key].(string); s != "" {
			fmt.Fprintf(&b, "%s: %s\n", label, s)
		}
	}
	text("When", "when")
	text("Goal", "goal")
	if steps, _ := n.Fields["steps"].([]any); len(steps) > 0 {
		b.WriteString("Steps:\n")
		for _, x := range steps {
			s, _ := x.(map[string]any)
			head := []string{fmt.Sprint(s["id"])}
			for _, k := range []string{"role", "model"} {
				if v, _ := s[k].(string); v != "" {
					head = append(head, k+" "+v)
				}
			}
			if uses, _ := s["uses"].([]any); len(uses) > 0 {
				head = append(head, "uses "+strings.Trim(fmt.Sprint(uses), "[]"))
			}
			fmt.Fprintf(&b, "- %s\n  task: %v\n", strings.Join(head, " · "), s["task"])
			for _, k := range []string{"tools", "then"} {
				if v, _ := s[k].(string); v != "" {
					fmt.Fprintf(&b, "  %s: %s\n", k, v)
				}
			}
		}
	}
	text("Limits", "limits")
	text("Cause", "cause")
	return b.String()
}

// CheckLearned refuses what Learn would refuse, before the Mayor's turn is accepted: the message
// is what the Mayor is told, so it fixes the playbook in the same turn.
func CheckLearned(ctx context.Context, db *pgxpool.Pool, l Learned) error {
	if !playbookID.MatchString(l.Playbook) {
		return fmt.Errorf("playbook: the id is playbook/<slug> in lower case with dashes, not %q", l.Playbook)
	}
	if len(l.Note) > 500 || len(l.Summary) > 300 {
		return errors.New("playbook: note is at most 500 characters, summary at most 300")
	}
	cur, err := Get(ctx, db, l.Playbook)
	switch {
	case errors.Is(err, ErrNotFound):
		if strings.TrimSpace(l.Title) == "" || l.Fields["goal"] == nil || l.Fields["steps"] == nil {
			return fmt.Errorf("playbook: %s does not exist yet; a new one needs title, goal and steps", l.Playbook)
		}
		// one playbook per job: a new one whose title finds an existing one is that job again
		hits, err := Find(ctx, db, client.KnowFind{Q: l.Title, Type: "playbook", Limit: 1}, nil)
		if err != nil {
			return err
		}
		if len(hits) == 1 && hits[0].Score > FindThreshold*2 {
			return fmt.Errorf("playbook: %s (%s) looks like this job already. Report on that one (id: %s, worked, note, and the fields to correct) instead of writing %s",
				hits[0].ID, hits[0].Title, hits[0].ID, l.Playbook)
		}
		cur = &client.KnowNode{Fields: map[string]any{}}
	case err != nil:
		return err
	case len(l.Fields) == 0 && l.Summary == "" && l.Worked == nil && strings.TrimSpace(l.Note) == "":
		return errors.New("playbook: say whether it worked (worked, note) or what changes in it")
	}
	t, err := Builtin("playbook")
	if err != nil {
		return err
	}
	if err := change(t, Mayor, maps.Clone(cur.Fields), l.Fields, append([]string{"state"}, mapKeys(l.Fields)...)); err != nil {
		return fmt.Errorf("playbook: %w", err)
	}
	return nil
}

// Learn writes what a Mayor's answer says about a playbook, as producer:mayor: a new playbook is
// created, an existing one gets the changed fields, and either way its log gets one line naming
// the Work, keyed by it, so a replay adds nothing. What the Mayor writes is not yet read
// by the overseer: a new playbook is not reviewed, and the store sets reviewed false on every
// change of its version (reviewRule). The playbook is linked to the work node
// it was learned from and to the systems it applies to.
func Learn(ctx context.Context, db DB, inv, work string, systems []string, l Learned) error {
	fields := maps.Clone(l.Fields)
	cur, err := Get(ctx, db, l.Playbook)
	what := "used"
	switch {
	case errors.Is(err, ErrNotFound):
		_, slug, _ := strings.Cut(l.Playbook, "/")
		_, err = Create(ctx, db, Mayor, client.KnowNew{Type: "playbook", Slug: slug, Title: l.Title, State: l.Summary, Fields: fields})
		what = "written"
	case err == nil && (len(fields) > 0 || l.Summary != ""):
		p := client.KnowPatch{Fields: fields}
		if l.Summary != "" {
			p.State = &l.Summary
		}
		_, err = Update(ctx, db, Mayor, cur.ID, p)
		what = "changed"
	}
	if err != nil {
		return err
	}
	line := what + " in " + inv
	if l.Worked != nil {
		line += map[bool]string{true: ": it held", false: ": it did not hold"}[*l.Worked]
	}
	if n := strings.TrimSpace(l.Note); n != "" {
		line += ". " + n
	}
	if _, err := AddEntry(ctx, db, Mayor, l.Playbook, client.KnowEntryIn{Section: "log", Text: line, Key: "inv:" + inv + ":playbook:" + l.Playbook}); err != nil {
		return err
	}
	if what == "used" {
		return nil
	}
	if work != "" {
		if _, err := Link(ctx, db, Mayor, client.KnowEdge{Src: l.Playbook, Rel: "learned_from", Dst: work}, true); err != nil && !errors.Is(err, ErrNotFound) {
			return err
		}
	}
	for _, s := range systems {
		if _, err := Link(ctx, db, Mayor, client.KnowEdge{Src: l.Playbook, Rel: "applies_to", Dst: s}, true); err != nil && !errors.Is(err, ErrNotFound) {
			return err
		}
	}
	return nil
}

func mapKeys(m map[string]any) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	return out
}
