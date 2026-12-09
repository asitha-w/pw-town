package flow

// A Work meets Town knowledge: the nodes it concerns and what workers are told about them when it
// starts, and what it learned when it ends.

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

// Producer is who writes what a Work learned into knowledge.
const Producer = "producer:work"

// known is what a Work settled about knowledge: the node ids and their describe text.
type known struct {
	Nodes []string `json:"nodes"`
	Text  string   `json:"text"`
}

// knownNodes picks a Work's nodes: those it was started with (the finding's, pw ask --nodes), else
// the top 3 of find on the goal above know.FindThreshold. A playbook is not among them: it is the
// Mayor's to read (bestPlaybook). An id with no node is dropped, never created.
func (c *Core) knownNodes(ctx context.Context, goal string, nodes []string) (known, error) {
	k := known{Nodes: []string{}}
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
	var b strings.Builder
	for _, n := range nodes {
		d, err := know.Describe(ctx, c.Pool, n)
		if errors.Is(err, know.ErrNotFound) || errors.Is(err, know.ErrInvalid) {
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
	return k, nil
}

// toKnowledge merges what a Work learned into knowledge: a log entry on its own node work/<work-n>
// (made here, titled by the Work, linked to the systems among its nodes) and, for an answer, on
// each of its nodes too. Keys carry the Work and a hash of the text, so a replay is a no-op.
func (c *Core) toKnowledge(ctx context.Context, id, short string, in WorkIn, nodes []string, out WorkOut, answer string) error {
	if short == "" {
		return nil
	}
	text := answer
	if text == "" {
		text = out.Outcome + ": " + out.Reason
	}
	sum := sha256.Sum256([]byte(text))
	h := hex.EncodeToString(sum[:4])
	body := runes.Cut(fmt.Sprintf("%s (%s, from %s %s): %s", short, out.Outcome, in.Source, in.Key, text), 2000, "")
	own := client.KnowLine{Node: "work/" + short, Type: "work", Title: runes.Cut(in.Title, 120, ""), Log: body, Key: "work:" + id + ":" + h}
	for _, n := range nodes {
		if strings.HasPrefix(n, "system/") {
			own.Links = append(own.Links, client.KnowLink{Rel: "concerns", To: n})
		}
		if answer == "" || n == own.Node {
			continue
		}
		e := client.KnowEntryIn{Section: "log", Text: body, Key: fmt.Sprintf("work:%s:%s:%s", id, n, h)}
		if _, err := know.AddEntry(ctx, c.Pool, Producer, n, e); err != nil && !errors.Is(err, know.ErrNotFound) {
			return err
		}
	}
	return pgx.BeginFunc(ctx, c.Pool, func(tx pgx.Tx) error { return know.Apply(ctx, tx, Producer, id, []client.KnowLine{own}) })
}
