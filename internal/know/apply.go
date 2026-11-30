package know

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"maps"
	"reflect"
	"strings"

	"github.com/asitha-w/pw-town/internal/api/client"
)

// Apply writes one run of a watch with output: knowledge as producer (producer:<watch>), through
// the ownership checks every writer meets; db is the run's one transaction, so a refused line
// leaves nothing of the run. A node or link target that does not exist is created (titled by its
// slug when the line has none; a work node starts active, a field the core sets); a producer's
// priority is dropped while a human set it (x-owner-rule); a log line's key is the line's key, else
// the run and the node, under watch:<name>:, so a replay adds nothing. With links_complete the
// producer's edges from or to the node that no line of the run reports are removed.
func Apply(ctx context.Context, db DB, producer, run string, lines []client.KnowLine) error {
	var src, rel, dst []string // every edge the run reports
	for i, l := range lines {
		err := applyLine(ctx, db, producer, run, l)
		for _, ln := range l.Links {
			if err == nil {
				if err = ensure(ctx, db, producer, ln.To, "", nil); err == nil {
					_, err = Link(ctx, db, producer, client.KnowEdge{Src: l.Node, Rel: ln.Rel, Dst: ln.To}, true)
				}
			}
			src, rel, dst = append(src, l.Node), append(rel, ln.Rel), append(dst, ln.To)
		}
		if err != nil {
			return fmt.Errorf("line %d (%s): %w", i+1, l.Node, err)
		}
	}
	for _, l := range lines {
		if !l.LinksComplete {
			continue
		}
		if _, err := db.Exec(ctx, `WITH gone AS (DELETE FROM knowledge.edges e WHERE e.by = $1 AND (e.src = $2 OR e.dst = $2)
			AND NOT EXISTS (SELECT 1 FROM unnest($3::text[], $4::text[], $5::text[]) r(s, rl, d) WHERE r.s = e.src AND r.rl = e.rel AND r.d = e.dst)
			RETURNING e.src) UPDATE knowledge.nodes SET version = version + 1, updated_at = now(), updated_by = $1
			WHERE id IN (SELECT src FROM gone)`, producer, l.Node, src, rel, dst); err != nil {
			return fmt.Errorf("links of %s: %w", l.Node, err)
		}
	}
	return nil
}

func applyLine(ctx context.Context, db DB, producer, run string, l client.KnowLine) error {
	if typ, _, _ := strings.Cut(l.Node, "/"); typ != l.Type {
		return fmt.Errorf("%w: node %s is not of type %s", ErrInvalid, l.Node, l.Type)
	}
	fields := maps.Clone(l.Fields)
	cur, err := Get(ctx, db, l.Node)
	if errors.Is(err, ErrNotFound) {
		err = ensure(ctx, db, producer, l.Node, l.Title, fields)
	} else if err == nil {
		if cur.Fields["priority_by"] == Human {
			delete(fields, "priority")
			delete(fields, "priority_by")
		}
		maps.DeleteFunc(fields, func(k string, v any) bool { return reflect.DeepEqual(cur.Fields[k], v) })
		if len(fields) > 0 {
			_, err = Update(ctx, db, producer, l.Node, client.KnowPatch{Fields: fields})
		}
	}
	if err != nil || l.Log == "" {
		return err
	}
	key := "watch:" + strings.TrimPrefix(producer, "producer:") + ":" + cmp.Or(l.Key, run+":"+l.Node)
	_, err = AddEntry(ctx, db, producer, l.Node, client.KnowEntryIn{Section: "log", Text: l.Log, Key: key})
	return err
}

// ensure creates the node id as producer when it does not exist.
func ensure(ctx context.Context, db DB, producer, id, title string, fields map[string]any) error {
	if _, err := Get(ctx, db, id); !errors.Is(err, ErrNotFound) {
		return err
	}
	typ, slug, _ := strings.Cut(id, "/")
	var defaults map[string]any
	if typ == "work" {
		defaults = map[string]any{"stage": "active"}
	}
	_, err := create(ctx, db, producer, client.KnowNew{Type: typ, Slug: slug, Title: cmp.Or(title, slug), Fields: fields}, defaults)
	return err
}
