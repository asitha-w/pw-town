package know

import (
	"context"
	"embed"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"regexp"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

//go:embed types/*.json
var builtins embed.FS

// ErrBadType marks a type document the core will not store (the caller's input is wrong).
var ErrBadType = errors.New("bad type")

// Type is a knowledge type: who owns each field, column and entry section, and
// the relations its nodes may have. Schema is the document as stored.
type Type struct {
	Name      string
	Version   int
	Schema    json.RawMessage
	Owners    map[string]string // field, "title", "state", "decision", "context", "log" -> owner string
	Relations map[string]Relation
}

// Relation is one entry of x-relations: the types it may point at and the owners who may write it.
type Relation struct {
	To    []string `json:"to"`
	Owner string   `json:"owner"`
}

// outside are the names x-owners must give an owner: the node's columns and its entry sections.
var outside = []string{"title", "state", "decision", "context", "log"}

var (
	typeName = regexp.MustCompile(`^[a-z][a-z0-9-]{0,29}$`)                       // knowledge.types.name
	relName  = regexp.MustCompile(`^[a-z][a-z_]{0,29}$`)                          // knowledge.edges.rel
	owner    = regexp.MustCompile(`^(human|producer:(\*|[a-z][a-z0-9-]{0,39}))$`) // watch names: town.defs.name
)

func bad(format string, a ...any) error {
	return fmt.Errorf("%w: "+format, append([]any{ErrBadType}, a...)...)
}

// ParseType reads a type document and checks what the core relies on: a valid name in "title", an
// x-owner on every property, an owner for each of the columns and entry sections in x-owners,
// and well-formed x-relations. It does not check that relation targets exist (AddType does).
func ParseType(b []byte) (*Type, error) {
	var doc struct {
		Title      string `json:"title"`
		Properties map[string]struct {
			Owner string `json:"x-owner"`
		} `json:"properties"`
		Owners    map[string]string   `json:"x-owners"`
		Relations map[string]Relation `json:"x-relations"`
	}
	if err := json.Unmarshal(b, &doc); err != nil {
		return nil, bad("not a JSON object: %v", err)
	}
	if !typeName.MatchString(doc.Title) {
		return nil, bad("title %q is not a type name (%s)", doc.Title, typeName)
	}
	t := &Type{Name: doc.Title, Version: 1, Schema: json.RawMessage(b), Owners: map[string]string{}, Relations: doc.Relations}
	for name, p := range doc.Properties {
		if slices.Contains(outside, name) {
			return nil, bad("%s: property %q is a column or entry section; give its owner in x-owners", t.Name, name)
		}
		if !validOwner(p.Owner) {
			return nil, bad("%s: property %q has x-owner %q; want human, producer:<name> or producer:*, joined by |", t.Name, name, p.Owner)
		}
		t.Owners[name] = p.Owner
	}
	for _, name := range outside {
		if !validOwner(doc.Owners[name]) {
			return nil, bad("%s: x-owners.%s is %q; want human, producer:<name> or producer:*, joined by |", t.Name, name, doc.Owners[name])
		}
		t.Owners[name] = doc.Owners[name]
	}
	for rel, r := range t.Relations {
		if !relName.MatchString(rel) || len(r.To) == 0 || !validOwner(r.Owner) {
			return nil, bad("%s: relation %q needs a name like depends_on, a non-empty \"to\" and a valid \"owner\"", t.Name, rel)
		}
	}
	if _, err := compile(t); err != nil {
		return nil, bad("%s is not a JSON Schema: %v", t.Name, err)
	}
	return t, nil
}

func validOwner(s string) bool {
	for alt := range strings.SplitSeq(s, "|") {
		if !owner.MatchString(alt) {
			return false
		}
	}
	return s != ""
}

// Builtin is the built-in type name as compiled in, for a client that checks a write before
// sending it (pw know import).
func Builtin(name string) (*Type, error) {
	b, err := builtins.ReadFile("types/" + name + ".json")
	if err != nil {
		return nil, fmt.Errorf("%w: the town has no type %q (work, system, person, playbook)", ErrBadType, name)
	}
	return ParseType(b)
}

// LoadBuiltins stores the built-in types (work, system, person, playbook); a stored one that differs
// from this build's is replaced, so a town gets a type's new fields when it is updated. The core runs it
// after store.Migrate.
func LoadBuiltins(ctx context.Context, pool *pgxpool.Pool) error {
	names, _ := fs.Glob(builtins, "types/*.json") // the pattern is valid
	err := pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
		for _, name := range names {
			b, _ := builtins.ReadFile(name) // embedded
			t, err := ParseType(b)
			if err != nil {
				return fmt.Errorf("%s: %w", name, err)
			}
			if _, err := tx.Exec(ctx, `INSERT INTO knowledge.types (name, schema) VALUES ($1, $2)
				ON CONFLICT (name) DO UPDATE SET schema = excluded.schema, version = knowledge.types.version + 1
				WHERE knowledge.types.schema <> excluded.schema`, t.Name, string(b)); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return fmt.Errorf("load built-in types: %w", err)
	}
	return nil
}

// GetType reads a stored type.
func GetType(ctx context.Context, pool DB, name string) (*Type, error) {
	var b []byte
	var version int
	err := pool.QueryRow(ctx, `SELECT schema, version FROM knowledge.types WHERE name = $1`, name).Scan(&b, &version)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, fmt.Errorf("%w: no knowledge type %q", ErrUndeclared, name)
	}
	if err != nil {
		return nil, fmt.Errorf("get type %s: %w", name, err)
	}
	t, err := ParseType(b)
	if err != nil {
		return nil, fmt.Errorf("stored type %s: %w", name, err)
	}
	t.Version = version
	return t, nil
}
