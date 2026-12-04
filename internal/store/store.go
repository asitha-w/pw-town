// Package store holds the pgx pool, the embedded migrations and the two Postgres roles.
package store

import (
	"context"
	"embed"
	"fmt"
	"io/fs"
	"path"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

//go:embed migrations/*.sql roles.sql grant_dbos.sql move_case_seen.sql
var files embed.FS

// Role is a Postgres login role and its password (from .pw/secrets/).
type Role struct{ Name, Password string }

// PoolSize is the core's pool when its URL does not set pool_max_conns. pgx's own default is the
// machine's CPU count (at least 4), which on a small machine leaves too few connections for DBOS,
// the API and a burst of workflows together.
const PoolSize = 16

// Open connects to Postgres and migrates the schema.
func Open(ctx context.Context, url string) (*pgxpool.Pool, error) {
	cfg, err := pgxpool.ParseConfig(url)
	if err != nil {
		return nil, fmt.Errorf("open store: %w", err)
	}
	if !strings.Contains(url, "pool_max_conns") {
		cfg.MaxConns = max(cfg.MaxConns, PoolSize)
	}
	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		return nil, fmt.Errorf("open store: %w", err)
	}
	if err := Migrate(ctx, pool); err != nil {
		pool.Close()
		return nil, err
	}
	return pool, nil
}

// Migrate applies, in name order and in one transaction under an advisory lock, every embedded
// migration not yet in public.schema_migrations. With all of them applied it changes nothing.
func Migrate(ctx context.Context, pool *pgxpool.Pool) error {
	names, _ := fs.Glob(files, "migrations/*.sql") // sorted; the pattern is valid
	return run(ctx, pool, "migrate", func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(74800001); CREATE TABLE IF NOT EXISTS
			public.schema_migrations (name text PRIMARY KEY, applied_at timestamptz NOT NULL DEFAULT now())`); err != nil {
			return err
		}
		for _, name := range names {
			tag, err := tx.Exec(ctx, "INSERT INTO public.schema_migrations VALUES ($1) ON CONFLICT DO NOTHING", path.Base(name))
			if err != nil {
				return err
			}
			if tag.RowsAffected() == 1 {
				if err := execFile(ctx, tx, name); err != nil {
					return err
				}
			}
		}
		return nil
	})
}

// OldCaseShape says whether town.cases still has the shape from before Cases were live or gone
// and seen (its state column).
func OldCaseShape(ctx context.Context, pool *pgxpool.Pool) (bool, error) {
	var old bool
	err := pool.QueryRow(ctx, `select exists (select 1 from information_schema.columns
		where table_schema = 'town' and table_name = 'cases' and column_name = 'state')`).Scan(&old)
	return old, err
}

// MoveCaseSeen moves a town of the old Case shape to the new one (move_case_seen.sql), in one
// transaction under the migration lock; on a town of the new shape it changes nothing.
func MoveCaseSeen(ctx context.Context, pool *pgxpool.Pool) error {
	return run(ctx, pool, "move cases", func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(74800001)`); err != nil {
			return err
		}
		return execFile(ctx, tx, "move_case_seen.sql")
	})
}

// EnsureRoles creates or updates the core and DBOS login roles and makes the core the owner of
// the current database (roles.sql). pool must be a role that may create roles.
func EnsureRoles(ctx context.Context, pool *pgxpool.Pool, core, dbos Role) error {
	return run(ctx, pool, "roles", func(tx pgx.Tx) error {
		return execFile(ctx, tx, "roles.sql", core.Name, core.Password, dbos.Name, dbos.Password)
	})
}

// GrantDBOS gives the DBOS role its rights on the dbos schema and nothing else (grant_dbos.sql).
// The core runs it after DBOS has launched and created the schema.
func GrantDBOS(ctx context.Context, pool *pgxpool.Pool, dbosRole string) error {
	return run(ctx, pool, "grant dbos", func(tx pgx.Tx) error { return execFile(ctx, tx, "grant_dbos.sql", dbosRole) })
}

func run(ctx context.Context, pool *pgxpool.Pool, what string, f func(pgx.Tx) error) error {
	if err := pgx.BeginFunc(ctx, pool, f); err != nil {
		return fmt.Errorf("%s: %w", what, err)
	}
	return nil
}

// execFile runs an embedded SQL file with args as the transaction-local settings pw.arg1..n.
func execFile(ctx context.Context, tx pgx.Tx, name string, args ...string) error {
	sql, err := files.ReadFile(name)
	for i := 0; err == nil && i < len(args); i++ {
		_, err = tx.Exec(ctx, "SELECT set_config($1, $2, true)", fmt.Sprintf("pw.arg%d", i+1), args[i])
	}
	if err == nil {
		_, err = tx.Exec(ctx, string(sql))
	}
	if err != nil {
		return fmt.Errorf("%s: %w", name, err)
	}
	return nil
}
