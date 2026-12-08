package flow

// Investigations meet Town knowledge: the nodes an investigation concerns, what workers are
// told about them, and the answer written back onto them.

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/asitha-w/pw-town/internal/api/client"
	"github.com/asitha-w/pw-town/internal/know"
	"github.com/asitha-w/pw-town/internal/runes"
)

// KnownCap is the most characters of describe text a worker prompt carries.
const KnownCap = 6000

// Producer is who writes an investigation's answer onto its nodes.
const Producer = "producer:investigation"

// known is what the investigation settled about knowledge: the node ids and their describe text.
type known struct {
	Nodes []string `json:"nodes"`
	Text  string   `json:"text"`
}

// knownNodes picks the investigation's nodes: those it was opened with (the finding's, the
// watch's header, pw ask --nodes), else the plan's, else the top 3 of find on the goal above
// know.FindThreshold. A playbook is not among them: it is the Mayor's to read (bestPlaybook). An id with no node is dropped (kept in the Thread's details.nodes_dropped for
// the work log), never created. The kept ids are stored on the investigation.
func (c *Core) knownNodes(ctx context.Context, id, threadID, goal string, nodes, planNodes []string) (known, error) {
	var k known
	if len(nodes) == 0 {
		nodes = planNodes
	}
	if len(nodes) == 0 && strings.TrimSpace(goal) != "" {
		hits, err := know.Find(ctx, c.Pool, client.KnowFind{Q: goal, Type: "!playbook", Limit: 3}, nil)
		if err != nil {
			return k, err
		}
		for _, h := range hits {
			if h.Score > know.FindThreshold {
				nodes = append(nodes, h.ID)
			}
		}
	}
	var dropped []string
	var b strings.Builder
	for _, n := range nodes {
		d, err := know.Describe(ctx, c.Pool, n)
		if errors.Is(err, know.ErrNotFound) || errors.Is(err, know.ErrInvalid) {
			dropped = append(dropped, n)
			continue
		}
		if err != nil {
			return k, err
		}
		if slices.Contains(k.Nodes, d.Node.ID) {
			continue
		}
		k.Nodes = append(k.Nodes, d.Node.ID)
		if b.Len()+len(d.Text) < KnownCap {
			b.WriteString(d.Text + "\n")
		}
	}
	k.Text = b.String()
	if k.Nodes == nil {
		k.Nodes = []string{}
	}
	if _, err := c.Pool.Exec(ctx, `update town.investigations set nodes = $2 where id = $1`, id, k.Nodes); err != nil {
		return k, err
	}
	if len(dropped) > 0 {
		_, err := c.Pool.Exec(ctx, `update town.threads set details = details || jsonb_build_object('nodes_dropped',
			coalesce(details->'nodes_dropped', '{}') || jsonb_build_object($2::text, $3::text[])) where id = $1`, threadID, id, dropped)
		return k, err
	}
	return k, nil
}

// AnswerToKnowledge writes an investigation's answer as a log entry on each of its nodes, by
// producer:investigation, and on the Thread's own node work/<thread> (made here, titled by the Thread,
// linked to the systems among those nodes), so work the town did is found by the next search even
// when it concerned no node yet; with decide (pw answer --decide, the overseer's own word) also as a
// decision, by human. Keys carry the investigation, the node and a hash of the text, so a replay is
// a no-op and a different answer (yours replacing the Mayor's) adds its own line.
func (c *Core) AnswerToKnowledge(ctx context.Context, inv, text, by string, decide bool) error {
	var nodes []string
	var threadID, title string
	if err := c.Pool.QueryRow(ctx, `select i.nodes, t.id, t.title from town.investigations i join town.threads t on t.id = i.thread_id
		where i.id = $1`, inv).Scan(&nodes, &threadID, &title); err != nil {
		return err
	}
	own := client.KnowLine{Node: "work/" + threadID, Type: "work", Title: title}
	sum := sha256.Sum256([]byte(text))
	h := hex.EncodeToString(sum[:4])
	body := runes.Cut(fmt.Sprintf("answer of %s (by %s): %s", inv, by, text), 2000, "")
	own.Log, own.Key = body, fmt.Sprintf("inv:%s:answer:%s", inv, h)
	for _, n := range nodes {
		if n == own.Node {
			continue
		}
		if strings.HasPrefix(n, "system/") {
			own.Links = append(own.Links, client.KnowLink{Rel: "concerns", To: n})
		}
		e := client.KnowEntryIn{Section: "log", Text: body, Key: fmt.Sprintf("inv:%s:answer:%s:%s", inv, n, h)}
		if _, err := know.AddEntry(ctx, c.Pool, Producer, n, e); err != nil && !errors.Is(err, know.ErrNotFound) {
			return err
		}
		if decide {
			e = client.KnowEntryIn{Section: "decision", Text: runes.Cut(text, 2000, ""), Key: fmt.Sprintf("inv:%s:decide:%s:%s", inv, n, h)}
			if _, err := know.AddEntry(ctx, c.Pool, know.Human, n, e); err != nil && !errors.Is(err, know.ErrNotFound) {
				return err
			}
		}
	}
	return pgx.BeginFunc(ctx, c.Pool, func(tx pgx.Tx) error { return know.Apply(ctx, tx, Producer, inv, []client.KnowLine{own}) })
}
