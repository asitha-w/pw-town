package flow

// A Work meets Town knowledge: the nodes it concerns and what workers are told about them when it
// starts, its ledger on its own node at each milestone, and its answer when it ends.

import (
	"cmp"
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

// Producer is who writes a Work's ledger and what it learned into knowledge.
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
		hits, err := know.Find(ctx, c.Pool, client.KnowFind{Q: goal, Type: "!playbook", Limit: 3})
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

// note is one line of a Work's ledger. key names the milestone within the Work, so a step run
// again writes nothing twice; end marks the node done.
type note struct {
	key, text string
	end       bool
}

// WorkNode is the node of Work id: the one whose log holds the Work's started or ended line, keyed
// by its id ("" when none; found by the key alone, so also once the readable id short is pruned),
// and free, the first of work/<short>, work/<short>-2, ... no node has. A node not this Work's
// (carried from another town, made by hand or by a watch) is never taken: ids carry the town and
// never repeat in one. A Work that ended before its ledger began (2026-12-13) has no such line.
func WorkNode(ctx context.Context, db know.DB, id, short string) (own, free string) {
	db.QueryRow(ctx, `with c as (select i, 'work/' || $1 || case when i > 1 then '-' || i else '' end as n from generate_series(1, 99) i)
		select coalesce((select node_id from knowledge.entries where key = any($2) order by id limit 1), ''),
		coalesce((select n from c where $1 <> '' and not exists (select from knowledge.nodes k where k.id = n) order by i limit 1), '')`,
		short, []string{"work:" + id + ":started", "work:" + id + ":ended"}).Scan(&own, &free)
	return own, free
}

// ledger writes notes onto the Work's node (WorkNode) as producer:work, one commit: the node is
// made when missing (titled by the Work, linked to the systems it concerns), and each change the
// Work carried that is not on it yet goes first, from its call record. The lines are code's, from
// what the town recorded, never an agent's own account (docs/design/knowledge.md).
func (c *Core) ledger(ctx context.Context, id, short string, ns ...note) error {
	if short == "" || c.Know == nil || len(ns) == 0 {
		return nil
	}
	var title string
	nodes := []string{}
	c.Pool.QueryRow(ctx, `select title, nodes from town.work where id = $1`, id).Scan(&title, &nodes)
	who := know.Who{Writer: Producer, Work: short}
	return c.Know.Write(ctx, c.Pool, who, short+": "+ns[len(ns)-1].key, func(tx pgx.Tx) error {
		node, free := WorkNode(ctx, tx, id, short)
		if node == "" { // made now: a started line marks it this Work's; a Work's own goes first, so this one adds nothing then
			node, ns = free, append(ns, note{key: "started", text: "(its ledger starts at this milestone)"})
		}
		own := client.KnowLine{Node: node, Type: "work", Title: runes.Cut(cmp.Or(title, short), 120, "")}
		for _, n := range nodes {
			if strings.HasPrefix(n, "system/") {
				own.Links = append(own.Links, client.KnowLink{Rel: "concerns", To: n})
			}
		}
		if err := know.Apply(ctx, tx, Producer, id, []client.KnowLine{own}); err != nil {
			return err
		}
		rows, _ := tx.Query(ctx, `select id, coalesce(labels->>'connection', ''), coalesce(body->>'tool', ''), coalesce(body->'argv', '[]')
			from town.record where kind = $1 and work = $2 and labels->>'change' = 'yes' and labels->>'refused' = 'no' order by id`, RecordCall, id)
		var calls []note
		var rec int64
		var conn, tool string
		var argv []string
		if _, err := pgx.ForEachRow(rows, []any{&rec, &conn, &tool, &argv}, func() error {
			if slices.ContainsFunc(ns, func(n note) bool { return n.key == fmt.Sprintf("call:%d", rec) }) {
				return nil // a citizen's own line for the call goes in its place
			}
			calls = append(calls, note{key: fmt.Sprintf("call:%d", rec), text: runes.Cut(fmt.Sprintf("carried a change through %s: %s %s (record-%d)",
				conn, tool, strings.Join(argv, " "), rec), 500, "…")})
			return nil
		}); err != nil {
			return err
		}
		for _, n := range append(calls, ns...) {
			e := client.KnowEntryIn{Section: "log", Text: runes.Cut(n.text, 2000, "…"), Key: "work:" + id + ":" + n.key}
			if _, err := know.AddEntry(ctx, tx, Producer, node, e); err != nil {
				return err
			}
			if n.end {
				if _, err := know.Update(ctx, tx, Producer, node, client.KnowPatch{Fields: map[string]any{"stage": "done"}}); err != nil {
					return err
				}
			}
		}
		return nil
	})
}

// ended is a Work's last ledger line, and its answer onto each node it concerns. Keys carry the
// Work and a hash of the text, so a replay is a no-op.
func (c *Core) ended(ctx context.Context, id, short string, in WorkIn, nodes []string, out WorkOut, answer string) error {
	if short == "" {
		return nil
	}
	text := cmp.Or(answer, out.Outcome+": "+out.Reason)
	sum := sha256.Sum256([]byte(text))
	h := hex.EncodeToString(sum[:4])
	body := runes.Cut(fmt.Sprintf("%s (%s, from %s %s): %s", short, out.Outcome, in.Source, in.Key, text), 2000, "")
	how := strings.Join(slices.DeleteFunc([]string{out.Outcome, out.Reason, out.Closed}, func(s string) bool { return s == "" }), ", ")
	if err := c.ledger(ctx, id, short, note{key: "ended", text: "ended " + how + map[bool]string{true: ": " + answer}[answer != ""], end: true}); err != nil {
		return err
	}
	if answer == "" {
		return nil
	}
	return c.Know.Write(ctx, c.Pool, know.Who{Writer: Producer, Work: short}, short+": its answer onto the nodes it concerns", func(tx pgx.Tx) error {
		own, _ := WorkNode(ctx, tx, id, short)
		for _, n := range nodes { // reading a node is not concerning it: a system, or what the Work was started with, never what a search found
			if n == own || !strings.HasPrefix(n, "system/") && !slices.Contains(in.Nodes, n) && (in.Again == nil || n != in.Again.Node) {
				continue
			}
			e := client.KnowEntryIn{Section: "log", Text: body, Key: fmt.Sprintf("work:%s:%s:%s", id, n, h)}
			if _, err := know.AddEntry(ctx, tx, Producer, n, e); err != nil && !errors.Is(err, know.ErrNotFound) {
				return err
			}
		}
		return nil
	})
}
