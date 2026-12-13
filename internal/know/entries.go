package know

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/asitha-w/pw-town/internal/api/client"
)

const entryCols = `id, node_id, section, at, text, coalesce(ref, ''), by, coalesce(key, '')`

// AddEntry appends a decision, context or log entry to a node as writer and bumps the node's
// version. An entry whose key is stored already is a replay: nothing changes, and the stored entry
// comes back with Replayed set.
func AddEntry(ctx context.Context, pool DB, writer, ref string, in client.KnowEntryIn) (e client.KnowEntry, err error) {
	if !slices.Contains([]string{"decision", "context", "log"}, in.Section) || strings.TrimSpace(in.Text) == "" {
		return e, fmt.Errorf("%w: an entry needs a section (decision, context or log) and a text", ErrInvalid)
	}
	if in.At != nil && in.At.After(time.Now().Add(time.Minute)) {
		return e, fmt.Errorf("%w: an entry's time %s is in the future", ErrInvalid, in.At.UTC().Format(time.RFC3339))
	}
	if in.Section == "context" && in.Ref == "" {
		return e, fmt.Errorf("%w: a context entry needs a ref: the path or URL that holds the depth", ErrInvalid)
	}
	if strings.ContainsAny(in.Key, "\n") || strings.Contains(in.Key, "-->") {
		return e, fmt.Errorf("%w: a key is one line without -->", ErrInvalid)
	}
	in.Text, in.Ref = Masked(in.Text), Masked(in.Ref)
	err = pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
		n, err := lockNode(ctx, tx, ref)
		if err != nil {
			return err
		}
		t, err := GetType(ctx, tx, n.Type)
		if err != nil {
			return err
		}
		if err := Check(t, writer, []string{in.Section}); err != nil {
			return err
		}
		rows, err := tx.Query(ctx, `INSERT INTO knowledge.entries (node_id, section, text, ref, by, key, at)
			VALUES ($1, $2, $3, nullif($4, ''), $5, nullif($6, ''), date_trunc('second', coalesce($7, now()))) ON CONFLICT (key) DO NOTHING RETURNING `+entryCols,
			n.ID, in.Section, in.Text, in.Ref, writer, in.Key, in.At)
		if err != nil {
			return err
		}
		if e, err = pgx.CollectExactlyOneRow(rows, pgx.RowToStructByPos[client.KnowEntry]); err == nil {
			return touch(ctx, tx, n.ID, writer)
		}
		if !errors.Is(err, pgx.ErrNoRows) {
			return err
		}
		if rows, err = tx.Query(ctx, `SELECT `+entryCols+` FROM knowledge.entries WHERE key = $1`, in.Key); err != nil {
			return err
		}
		e, err = pgx.CollectExactlyOneRow(rows, pgx.RowToStructByPos[client.KnowEntry])
		e.Replayed = true
		return err
	})
	if err != nil {
		return client.KnowEntry{}, fmt.Errorf("add %s entry: %w", in.Section, err)
	}
	return e, nil
}

// Entries are a node's last n entries of section ("" for all sections; n 0 for all), oldest first.
func Entries(ctx context.Context, pool *pgxpool.Pool, ref, section string, n int) ([]client.KnowEntry, error) {
	id, err := Resolve(ctx, pool, ref)
	if err != nil {
		return nil, err
	}
	rows, err := pool.Query(ctx, `SELECT * FROM (SELECT `+entryCols+` FROM knowledge.entries
		WHERE node_id = $1 AND ($2 = '' OR section = $2) ORDER BY at DESC, id DESC LIMIT nullif($3, 0)) e
		ORDER BY at, id`, id, section, n)
	if err != nil {
		return nil, fmt.Errorf("entries of %s: %w", id, err)
	}
	es, err := pgx.CollectRows(rows, pgx.RowToStructByPos[client.KnowEntry])
	if err != nil {
		return nil, fmt.Errorf("entries of %s: %w", id, err)
	}
	return es, nil
}

// Link adds (add) or removes the edge e as writer, checked by CheckEdge, and bumps the source
// node's version when the edge changed. An edge already there, or already gone, changes nothing.
func Link(ctx context.Context, pool DB, writer string, e client.KnowEdge, add bool) (out client.KnowEdge, err error) {
	err = pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
		src, err := lockNode(ctx, tx, e.Src)
		if err != nil {
			return err
		}
		dstID, err := Resolve(ctx, tx, e.Dst)
		if err != nil {
			return err
		}
		var dstType string
		if err := tx.QueryRow(ctx, `SELECT type FROM knowledge.nodes WHERE id = $1`, dstID).Scan(&dstType); errors.Is(err, pgx.ErrNoRows) {
			return fmt.Errorf("%w: no node %s", ErrNotFound, dstID)
		} else if err != nil {
			return err
		}
		if src.ID == dstID {
			return fmt.Errorf("%w: %s cannot point at itself", ErrInvalid, src.ID)
		}
		t, err := GetType(ctx, tx, src.Type)
		if err != nil {
			return err
		}
		if err := CheckEdge(t, e.Rel, dstType, writer); err != nil {
			return err
		}
		if add && e.Rel == "blocked_by" { // dst waiting on src would close a cycle
			var cycle bool
			if err := tx.QueryRow(ctx, `WITH RECURSIVE w(id) AS (SELECT $1::text UNION
				SELECT e.dst FROM knowledge.edges e JOIN w ON e.src = w.id AND e.rel = 'blocked_by')
				SELECT EXISTS (SELECT 1 FROM w WHERE id = $2)`, dstID, src.ID).Scan(&cycle); err != nil {
				return err
			}
			if cycle {
				return fmt.Errorf("%w: %s already waits on %s; blocking %s on it would close a cycle", ErrInvalid, dstID, src.ID, src.ID)
			}
		}
		out = client.KnowEdge{Src: src.ID, Rel: e.Rel, Dst: dstID, By: writer}
		q, args := `DELETE FROM knowledge.edges WHERE src = $1 AND rel = $2 AND dst = $3`, []any{out.Src, out.Rel, out.Dst}
		if add {
			q, args = `INSERT INTO knowledge.edges (src, rel, dst, by) VALUES ($1, $2, $3, $4) ON CONFLICT DO NOTHING`, append(args, writer)
		}
		tag, err := tx.Exec(ctx, q, args...)
		if err != nil {
			return err
		}
		if out.Changed = tag.RowsAffected() > 0; out.Changed {
			return touch(ctx, tx, src.ID, writer)
		}
		return nil
	})
	if err != nil {
		return client.KnowEdge{}, fmt.Errorf("%s %s %s: %w", e.Src, e.Rel, e.Dst, err)
	}
	return out, nil
}
