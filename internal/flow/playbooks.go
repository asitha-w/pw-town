package flow

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/asitha-w/pw-town/internal/api/client"
	"github.com/asitha-w/pw-town/internal/know"
	"github.com/asitha-w/pw-town/internal/plan"
	"github.com/asitha-w/pw-town/internal/town"
)

// LoadPlaybooks reads the playbook nodes of Town knowledge into cfg.Playbooks, which the Mayor is
// offered by title and plans are checked against. Called when a Work starts and when the page
// shows them.
func LoadPlaybooks(ctx context.Context, q know.DB, cfg *town.Config) error {
	rows, err := q.Query(ctx, `select id, title, coalesce(state, ''), fields, (select coalesce(array_agg(version), '{}')
		from knowledge.reviews r where r.playbook = n.id) from knowledge.nodes n where type = 'playbook' and fields->>'folded_into' is null
		order by updated_at desc limit 200`)
	if err != nil {
		return err
	}
	defer rows.Close()
	books := map[string]town.Playbook{}
	for rows.Next() {
		n := client.KnowNode{Type: "playbook"}
		var reviews []string
		if err := rows.Scan(&n.ID, &n.Title, &n.State, &n.Fields, &reviews); err != nil {
			return err
		}
		reviewed := slices.Contains(reviews, know.PlaybookVersion(n.Title, n.State, n.Fields))
		books[n.ID] = town.Playbook{ID: n.ID, Title: n.Title, Summary: n.State, Text: know.PlaybookText(&n, reviewed), Reviewed: reviewed}
	}
	cfg.Playbooks = books
	return rows.Err()
}

// RanOnBook is the playbook a Work runs on, as its row keeps it: the id and the version it read,
// and its search score (the record's match label). A playbook that is only help (a weak match, or
// one the Mayor judged did not fit) is kept as help, with why, and gives no id: the Work is at
// look and counts neither way for it.
type RanOnBook struct {
	ID      string  `json:"id,omitempty"`
	Version string  `json:"version,omitempty"`
	Score   float64 `json:"score,omitempty"`
	Steps   []any   `json:"-"` // its steps, for a known job's one step (plan.Known)
}

// bestPlaybook is the playbook that matches a Work's goal best, in full, as the Mayor reads it
// before it plans and each time it judges, and its id and version; "" when none is above
// know.FindThreshold. The search score only ranks: a goal that shares a word with one playbook
// tops it. So a match is strong only when the playbook says it is the job: its when names the
// watch that found the finding, or every word of its when is in the goal (Postgres's English
// words, so "pods" is "pod"). A weak match is help, not the job: why says so, and the Work runs
// at look with the text (docs/design/levels.md).
func (c *Core) bestPlaybook(ctx context.Context, goal, watch string) (text string, book RanOnBook, why string, err error) {
	if strings.TrimSpace(goal) == "" {
		return "", RanOnBook{}, "", nil
	}
	hits, err := know.Find(ctx, c.Pool, client.KnowFind{Q: goal, Type: "playbook", Limit: 1})
	if err != nil || len(hits) == 0 || hits[0].Score <= know.FindThreshold {
		return "", RanOnBook{}, "", err
	}
	n, err := know.Get(ctx, c.Pool, hits[0].ID)
	if errors.Is(err, know.ErrNotFound) {
		return "", RanOnBook{}, "", nil
	}
	if err != nil {
		return "", RanOnBook{}, "", err
	}
	v := know.PlaybookVersion(n.Title, n.State, n.Fields)
	at, err := know.ReviewedAt(ctx, c.Pool, n.ID, v)
	if err != nil {
		return "", RanOnBook{}, "", err
	}
	when, _ := n.Fields["when"].(string)
	strong := watch != "" && regexp.MustCompile(`(?i)(^|[^\w-])`+regexp.QuoteMeta(watch)+`($|[^\w-])`).MatchString(when)
	if !strong && strings.TrimSpace(when) != "" {
		if err := c.Pool.QueryRow(ctx, `select to_tsvector('english', $1) @@ plainto_tsquery('english', $2)`, goal, when).Scan(&strong); err != nil {
			return "", RanOnBook{}, "", err
		}
	}
	if !strong {
		why = fmt.Sprintf("matched playbook %s weakly: its level is not used (%s)", n.ID, map[bool]string{true: "it has no when to check the match against",
			false: "not every word of its when is in the goal" + map[bool]string{true: ", and it does not name the watch " + watch}[watch != ""]}[when == ""])
	}
	return know.PlaybookText(n, at != nil), RanOnBook{ID: n.ID, Version: v, Score: hits[0].Score, Steps: steps(n.Fields)}, why, nil
}

// Learned is a Mayor's playbook report as Town knowledge takes it, keyed by the Work's full id.
func Learned(l *plan.Learn, work string) know.Learned {
	return know.Learned{Playbook: l.ID, Worked: l.Worked, Note: l.Note, Title: l.Title, Summary: l.Summary, Fields: l.Fields, Key: work}
}

// learn writes what the Mayor's answer says about a playbook. What Town knowledge refuses (the
// API checked it when the turn came in, so only a change in between can) is dropped: an answer
// is never lost to its playbook.
func (c *Core) learn(ctx context.Context, work, short string, nodes []string, l *plan.Learn) error {
	var systems []string
	for _, n := range nodes {
		if strings.HasPrefix(n, "system/") {
			systems = append(systems, n)
		}
	}
	err := c.Know.Write(ctx, c.Pool, know.Who{Writer: know.Mayor, Work: short}, short+": the Mayor's report on "+l.ID, func(tx pgx.Tx) error {
		node, _ := WorkNode(ctx, tx, work, short)
		return know.Learn(ctx, tx, short, node, systems, Learned(l, work))
	})
	for _, refused := range []error{know.ErrInvalid, know.ErrNotOwner, know.ErrUndeclared, know.ErrConflict, know.ErrNotFound} {
		if errors.Is(err, refused) {
			return nil
		}
	}
	return err
}

func steps(fields map[string]any) []any {
	s, _ := fields["steps"].([]any)
	return s
}
