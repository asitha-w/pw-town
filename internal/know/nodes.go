package know

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strings"
	"sync"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/santhosh-tekuri/jsonschema/v6"

	"github.com/asitha-w/pw-town/internal/api/client"
)

var (
	// ErrNotFound: no node has that id, or a short id matches none.
	ErrNotFound = errors.New("not found")
	// ErrConflict: the node exists already, or changed since the version the writer read.
	ErrConflict = errors.New("conflict")
	// ErrInvalid: a value the type or the table refuses (a slug, a field value, a long state).
	ErrInvalid = errors.New("invalid")
)

// Human is the writer of everything that comes through the session's token: the overseer.
const Human = "human"

var slugRe = regexp.MustCompile(`^[a-z0-9][a-z0-9-]*$`)

// DB is a pool or a transaction: the verbs a watch's knowledge output uses take either, so one run
// is applied in one transaction (each verb's own transaction is then a savepoint).
type DB interface {
	Begin(context.Context) (pgx.Tx, error)
	Exec(context.Context, string, ...any) (pgconn.CommandTag, error)
	Query(context.Context, string, ...any) (pgx.Rows, error)
	QueryRow(context.Context, string, ...any) pgx.Row
}

type querier interface {
	QueryRow(context.Context, string, ...any) pgx.Row
	Query(context.Context, string, ...any) (pgx.Rows, error)
}

// Resolve turns a short id into a node id: "431" is the one node whose slug is 431 or, for work,
// ends in -431. An id with a slash is returned as it is.
func Resolve(ctx context.Context, q querier, ref string) (string, error) {
	if strings.Contains(ref, "/") {
		return ref, nil
	}
	if !slugRe.MatchString(ref) {
		return "", fmt.Errorf("%w: %q is neither <type>/<slug> nor a short id", ErrInvalid, ref)
	}
	rows, _ := q.Query(ctx, `SELECT id FROM knowledge.nodes WHERE split_part(id, '/', 2) = $1
		OR id LIKE 'work/%-' || $1 ORDER BY id LIMIT 5`, ref)
	ids, err := pgx.CollectRows(rows, pgx.RowTo[string])
	switch {
	case err != nil:
		return "", fmt.Errorf("resolve %s: %w", ref, err)
	case len(ids) == 0:
		return "", fmt.Errorf("%w: no node matches %q", ErrNotFound, ref)
	case len(ids) > 1:
		return "", fmt.Errorf("%w: %q matches %s; give the full id", ErrInvalid, ref, strings.Join(ids, ", "))
	}
	return ids[0], nil
}

const nodeCols = `id, type, title, coalesce(state, ''), fields, version, updated_at, updated_by`

func scanNode(row pgx.Row, id string) (*client.KnowNode, error) {
	n := &client.KnowNode{}
	err := row.Scan(&n.ID, &n.Type, &n.Title, &n.State, &n.Fields, &n.Version, &n.UpdatedAt, &n.UpdatedBy)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, fmt.Errorf("%w: no node %s", ErrNotFound, id)
	}
	if err != nil {
		return nil, fmt.Errorf("node %s: %w", id, err)
	}
	return n, nil
}

// Get reads a node by id or short id.
func Get(ctx context.Context, pool DB, ref string) (*client.KnowNode, error) {
	id, err := Resolve(ctx, pool, ref)
	if err != nil {
		return nil, err
	}
	return scanNode(pool.QueryRow(ctx, `SELECT `+nodeCols+` FROM knowledge.nodes WHERE id = $1`, id), id)
}

// Create makes the node <type>/<slug> as writer. An existing id is ErrConflict.
func Create(ctx context.Context, pool DB, writer string, in client.KnowNew) (*client.KnowNode, error) {
	return create(ctx, pool, writer, in, nil)
}

// create is Create with defaults: fields the core sets on a new node whoever creates it (a work
// node a producer makes is stage active), not checked against the writer.
func create(ctx context.Context, pool DB, writer string, in client.KnowNew, defaults map[string]any) (*client.KnowNode, error) {
	if !slugRe.MatchString(in.Slug) || strings.TrimSpace(in.Title) == "" {
		return nil, fmt.Errorf("%w: a node needs a slug like %s and a title", ErrInvalid, slugRe)
	}
	t, err := GetType(ctx, pool, in.Type)
	if err != nil {
		return nil, err
	}
	fields := maps.Clone(defaults)
	if fields == nil {
		fields = map[string]any{}
	}
	names := append([]string{"title"}, slices.Collect(maps.Keys(in.Fields))...)
	if in.State != "" {
		names = append(names, "state")
	}
	if len(in.State) > 300 {
		return nil, fmt.Errorf("%w: state is %d characters; at most 300: one sentence", ErrInvalid, len(in.State))
	}
	in.Title, in.State = Masked(in.Title), Masked(in.State)
	if err := change(t, writer, fields, maskAll(in.Fields).(map[string]any), names); err != nil {
		return nil, err
	}
	id := in.Type + "/" + in.Slug
	n, err := scanNode(pool.QueryRow(ctx, `INSERT INTO knowledge.nodes (id, type, title, state, fields, updated_by)
		VALUES ($1, $2, $3, nullif($4, ''), $5, $6) ON CONFLICT DO NOTHING RETURNING `+nodeCols, id, t.Name, in.Title, in.State, fields, writer), id)
	if errors.Is(err, ErrNotFound) {
		return nil, fmt.Errorf("%w: %s exists already", ErrConflict, id)
	}
	return n, err
}

// Update changes the title, state and fields of a node as writer. A non-zero p.Version that is
// not the node's version is ErrConflict; a field set to null is removed.
func Update(ctx context.Context, pool DB, writer, ref string, p client.KnowPatch) (n *client.KnowNode, err error) {
	err = pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
		cur, err := lockNode(ctx, tx, ref)
		if err != nil {
			return err
		}
		if p.Version != 0 && p.Version != cur.Version {
			return fmt.Errorf("%w: %s is at version %d, you read %d; read it again", ErrConflict, cur.ID, cur.Version, p.Version)
		}
		if p.Title != nil && writer != Human {
			return fmt.Errorf("%w: %s may not change the title of %s; a producer sets title only when it creates the node", ErrNotOwner, writer, cur.ID)
		}
		if p.State != nil && len(*p.State) > 300 {
			return fmt.Errorf("%w: state is %d characters; at most 300: one sentence", ErrInvalid, len(*p.State))
		}
		t, err := GetType(ctx, tx, cur.Type)
		if err != nil {
			return err
		}
		names := slices.Collect(maps.Keys(p.Fields))
		for name, set := range map[string]bool{"title": p.Title != nil, "state": p.State != nil} {
			if set {
				names = append(names, name)
			}
		}
		p.Title, p.State = maskPtr(p.Title), maskPtr(p.State)
		if p.Fields != nil {
			p.Fields = maskAll(p.Fields).(map[string]any)
		}
		before := PlaybookVersion(cur.Title, cur.State, cur.Fields)
		if err := change(t, writer, cur.Fields, p.Fields, names); err != nil {
			return err
		}
		if n, err = scanNode(tx.QueryRow(ctx, `UPDATE knowledge.nodes SET title = coalesce($2, title), state = coalesce($3, state),
			fields = $4, version = version + 1, updated_at = now(), updated_by = $5 WHERE id = $1 RETURNING `+nodeCols,
			cur.ID, p.Title, p.State, cur.Fields, writer), cur.ID); err != nil {
			return err
		}
		return moved(ctx, tx, n.Type, n.ID, before, PlaybookVersion(n.Title, n.State, n.Fields))
	})
	return n, err
}

// change checks writer may write names, applies the value rules, merges ch into fields and
// validates the result against the type.
func change(t *Type, writer string, fields, ch map[string]any, names []string) error {
	if err := Check(t, writer, names); err != nil {
		return err
	}
	// x-owner-rule on priority: a human's priority stays until a human says otherwise
	_, p := ch["priority"]
	_, pb := ch["priority_by"]
	if writer != Human && fields["priority_by"] == Human && (p || pb) {
		return fmt.Errorf("%w: %s may not change priority of a %s node while priority_by is human", ErrNotOwner, writer, t.Name)
	}
	if _, has := t.Owners["priority_by"]; writer == Human && p && !pb && has {
		fields["priority_by"] = Human
	}
	for k, v := range ch {
		if v == nil {
			delete(fields, k)
		} else {
			fields[k] = v
		}
	}
	sch, err := compile(t)
	if err == nil {
		err = sch.Validate(map[string]any(fields))
	}
	if err != nil {
		return fmt.Errorf("%w: %s fields: %s", ErrInvalid, t.Name, strings.Join(strings.Fields(err.Error()), " "))
	}
	return nil
}

var schemas sync.Map // the type document -> *jsonschema.Schema

// compile is the JSON Schema of a type, compiled once per document.
func compile(t *Type) (*jsonschema.Schema, error) {
	if s, ok := schemas.Load(string(t.Schema)); ok {
		return s.(*jsonschema.Schema), nil
	}
	doc, err := jsonschema.UnmarshalJSON(strings.NewReader(string(t.Schema)))
	if err != nil {
		return nil, err
	}
	c := jsonschema.NewCompiler()
	if err := c.AddResource(t.Name+".json", doc); err != nil {
		return nil, err
	}
	s, err := c.Compile(t.Name + ".json")
	if err == nil {
		schemas.Store(string(t.Schema), s)
	}
	return s, err
}

// lockNode reads a node for update inside tx.
func lockNode(ctx context.Context, tx pgx.Tx, ref string) (*client.KnowNode, error) {
	id, err := Resolve(ctx, tx, ref)
	if err != nil {
		return nil, err
	}
	return scanNode(tx.QueryRow(ctx, `SELECT `+nodeCols+` FROM knowledge.nodes WHERE id = $1 FOR UPDATE`, id), id)
}

// touch bumps a node's version and stamps the writer, after an entry or an edge changed.
func touch(ctx context.Context, tx pgx.Tx, id, writer string) error {
	_, err := tx.Exec(ctx, `UPDATE knowledge.nodes SET version = version + 1, updated_at = now(), updated_by = $2
		WHERE id = $1`, id, writer)
	return err
}

// List reads nodes of a type ("" all) and stage ("" any), newest change first, at most limit
// (0 or over 10000: 500): GET /v1/know/nodes.
func List(ctx context.Context, pool *pgxpool.Pool, typ, stage string, limit int) ([]client.KnowNode, error) {
	if limit <= 0 || limit > 10000 {
		limit = 500
	}
	rows, _ := pool.Query(ctx, `SELECT `+nodeCols+` FROM knowledge.nodes WHERE ($1 = '' OR type = $1)
		AND ($2 = '' OR fields->>'stage' = $2) ORDER BY updated_at DESC, id LIMIT $3`, typ, stage, limit)
	ns, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (client.KnowNode, error) {
		n, err := scanNode(r, "")
		return *n, err
	})
	if err != nil {
		return nil, fmt.Errorf("list nodes: %w", err)
	}
	return ns, nil
}
