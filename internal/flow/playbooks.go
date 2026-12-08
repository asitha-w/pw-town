package flow

import (
	"context"
	"errors"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/asitha-w/pw-town/internal/api/client"
	"github.com/asitha-w/pw-town/internal/inbox"
	"github.com/asitha-w/pw-town/internal/know"
	"github.com/asitha-w/pw-town/internal/plan"
	"github.com/asitha-w/pw-town/internal/town"
)

// LoadPlaybooks reads the playbook nodes of Town knowledge into cfg.Playbooks, which the Mayor is
// offered by title and plans are checked against. Called when an investigation starts, when a
// plan is submitted and when the page shows them.
// q is the caller's transaction when it holds one, so the read never waits for a second connection.
func LoadPlaybooks(ctx context.Context, q inbox.Q, cfg *town.Config) error {
	rows, err := q.Query(ctx, `select id, title, coalesce(state, ''), fields
		from knowledge.nodes where type = 'playbook' and fields->>'folded_into' is null order by updated_at desc limit 200`)
	if err != nil {
		return err
	}
	defer rows.Close()
	books := map[string]town.Playbook{}
	for rows.Next() {
		n := client.KnowNode{Type: "playbook"}
		if err := rows.Scan(&n.ID, &n.Title, &n.State, &n.Fields); err != nil {
			return err
		}
		reviewed, _ := n.Fields["reviewed"].(bool)
		books[n.ID] = town.Playbook{ID: n.ID, Title: n.Title, Summary: n.State, Text: know.PlaybookText(&n), Reviewed: reviewed}
	}
	cfg.Playbooks = books
	return rows.Err()
}

// bestPlaybook is the playbook that matches an investigation's goal best, in full, as the Mayor
// reads it before it plans and each time it judges; "" when none is above know.FindThreshold.
func (c *Core) bestPlaybook(ctx context.Context, goal string) (string, error) {
	if strings.TrimSpace(goal) == "" {
		return "", nil
	}
	hits, err := know.Find(ctx, c.Pool, client.KnowFind{Q: goal, Type: "playbook", Limit: 1}, nil)
	if err != nil || len(hits) == 0 || hits[0].Score <= know.FindThreshold {
		return "", err
	}
	n, err := know.Get(ctx, c.Pool, hits[0].ID)
	if errors.Is(err, know.ErrNotFound) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	return know.PlaybookText(n), nil
}

// Learned is a Mayor's playbook report as Town knowledge takes it.
func Learned(l *plan.Learn) know.Learned {
	return know.Learned{Playbook: l.ID, Worked: l.Worked, Note: l.Note, Title: l.Title, Summary: l.Summary, Fields: l.Fields}
}

// learn writes what the Mayor's answer says about a playbook. What Town knowledge refuses (the
// API checked it when the turn came in, so only a change in between can) is dropped: an answer
// is never lost to its playbook.
func (c *Core) learn(ctx context.Context, inv, threadID string, nodes []string, l *plan.Learn) error {
	var systems []string
	for _, n := range nodes {
		if strings.HasPrefix(n, "system/") {
			systems = append(systems, n)
		}
	}
	err := pgx.BeginFunc(ctx, c.Pool, func(tx pgx.Tx) error {
		return know.Learn(ctx, tx, inv, "work/"+threadID, systems, Learned(l))
	})
	for _, refused := range []error{know.ErrInvalid, know.ErrNotOwner, know.ErrUndeclared, know.ErrConflict, know.ErrNotFound} {
		if errors.Is(err, refused) {
			return nil
		}
	}
	return err
}
