package know

// Dump and load: the whole knowledge schema in the format of pg_dump --data-only --schema=knowledge
// (its COPY blocks), so a file pg_dump wrote from any town's database, v1's too (the schema is the
// same), loads as a file pw know dump wrote. Embeddings are left out: a loaded node is not embedded.

import (
	"bufio"
	"bytes"
	"context"
	"fmt"
	"io"
	"regexp"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/asitha-w/pw-town/internal/api/client"
)

// dumped are the tables in the order a load reads them, each with the columns a dump writes.
var dumped = []struct{ table, cols, order string }{
	{"types", "name, schema, version", "name"},
	{"nodes", `id, type, title, state, fields, version, created_at, updated_at, updated_by`, "id"},
	{"entries", `id, node_id, section, at, text, ref, "by", key`, "id"},
	{"edges", `src, rel, dst, "by", at`, "src, rel, dst"},
}

// Dump writes the knowledge schema to w as COPY blocks.
func Dump(ctx context.Context, pool *pgxpool.Pool, w io.Writer) error {
	conn, err := pool.Acquire(ctx)
	if err != nil {
		return err
	}
	defer conn.Release()
	fmt.Fprintln(w, "-- pw know dump: the knowledge schema, in pg_dump's COPY format; embeddings left out (not embedded)")
	for _, d := range dumped {
		fmt.Fprintf(w, "\nCOPY knowledge.%s (%s) FROM stdin;\n", d.table, d.cols)
		if _, err := conn.Conn().PgConn().CopyTo(ctx, w, fmt.Sprintf("copy (select %s from knowledge.%s order by %s) to stdout", d.cols, d.table, d.order)); err != nil {
			return err
		}
		fmt.Fprintln(w, `\.`)
	}
	return nil
}

var copyLine = regexp.MustCompile(`^COPY "?knowledge"?\."?([a-z]+)"? \(([^)]*)\) FROM stdin;$`)

// Load reads a dump (pw know dump's, or pg_dump's of the knowledge schema) into the town in one
// transaction: the types it lacks, every node (refused when the town has one of them, unless
// replace), the entries whose idempotency key it has not stored, and the edges. Anything outside
// the knowledge tables' COPY blocks is ignored.
func Load(ctx context.Context, pool *pgxpool.Pool, r io.Reader, replace bool) (client.KnowLoad, error) {
	var out client.KnowLoad
	tx, err := pool.Begin(ctx)
	if err != nil {
		return out, err
	}
	defer tx.Rollback(ctx)
	seen := map[string]bool{}
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 1<<20), 64<<20)
	for sc.Scan() {
		m := copyLine.FindStringSubmatch(sc.Text())
		if m == nil || !strings.Contains(" types nodes entries edges ", " "+m[1]+" ") {
			continue
		}
		var cols []string
		for _, c := range strings.Split(m[2], ",") {
			cols = append(cols, pgx.Identifier{strings.Trim(strings.TrimSpace(c), `"`)}.Sanitize())
		}
		var rows bytes.Buffer
		for sc.Scan() && sc.Text() != `\.` {
			rows.WriteString(sc.Text() + "\n")
		}
		t := "load_" + m[1]
		if _, err := tx.Exec(ctx, fmt.Sprintf("create temp table %s on commit drop as select %s from knowledge.%s with no data", t, strings.Join(cols, ", "), m[1])); err != nil {
			return out, fmt.Errorf("%w: %s: %v", ErrInvalid, m[1], err)
		}
		if _, err := tx.Conn().PgConn().CopyFrom(ctx, &rows, "copy "+t+" from stdin"); err != nil {
			return out, fmt.Errorf("%w: %s: %v", ErrInvalid, m[1], err)
		}
		seen[m[1]] = true
	}
	if err := sc.Err(); err != nil {
		return out, err
	}
	if !seen["nodes"] {
		return out, fmt.Errorf("%w: no COPY block for knowledge.nodes", ErrInvalid)
	}
	for _, d := range dumped { // a dump without entries or edges loads none
		if !seen[d.table] {
			if _, err := tx.Exec(ctx, fmt.Sprintf("create temp table load_%s on commit drop as select %s from knowledge.%s with no data", d.table, d.cols, d.table)); err != nil {
				return out, err
			}
		}
	}
	var clash []string
	if err := tx.QueryRow(ctx, `select coalesce(array_agg(id order by id), '{}') from load_nodes where id in (select id from knowledge.nodes)`).Scan(&clash); err != nil {
		return out, err
	}
	if len(clash) > 0 && !replace {
		return out, fmt.Errorf("%w: the town already has %d of the file's nodes (--replace overwrites them): %s", ErrConflict, len(clash),
			strings.Join(clash[:min(len(clash), 5)], ", "))
	}
	out.Replaced = len(clash)
	for _, q := range []struct {
		n   *int
		sql string
	}{
		{&out.Types, `insert into knowledge.types (name, schema, version) select name, schema, version from load_types on conflict (name) do nothing`},
		{nil, `delete from knowledge.nodes where id in (select id from load_nodes)`},
		{&out.Nodes, `insert into knowledge.nodes (id, type, title, state, fields, version, created_at, updated_at, updated_by)
			select id, type, title, state, fields, version, created_at, updated_at, updated_by from load_nodes`},
		{&out.Entries, `insert into knowledge.entries (node_id, section, at, text, ref, by, key)
			select node_id, section, at, text, ref, by, key from load_entries order by id on conflict (key) do nothing`},
		{&out.Edges, `insert into knowledge.edges (src, rel, dst, by, at) select src, rel, dst, by, at from load_edges on conflict do nothing`},
	} {
		tag, err := tx.Exec(ctx, q.sql)
		if err != nil {
			return out, fmt.Errorf("%w: %v", ErrInvalid, err)
		}
		if q.n != nil {
			*q.n = int(tag.RowsAffected())
		}
	}
	return out, tx.Commit(ctx)
}
