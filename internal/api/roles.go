package api

import (
	"context"
	"encoding/json"
	"errors"
	"io/fs"
	"net/http"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/asitha-w/pw-town/assets"
	"github.com/asitha-w/pw-town/internal/api/client"
	"github.com/asitha-w/pw-town/internal/flow"
	"github.com/asitha-w/pw-town/internal/inbox"
	"github.com/asitha-w/pw-town/internal/town"
)

// LoadRoles reads the live roles from town.defs into cfg.Roles, which plans are checked against
// and worker briefs are built from. A town that has never had a role gets the built-in ones first.
func LoadRoles(ctx context.Context, pool *pgxpool.Pool, cfg *town.Config) error {
	var n int
	if err := pool.QueryRow(ctx, `select count(*) from town.defs where kind = 'role'`).Scan(&n); err != nil {
		return err
	}
	if n == 0 {
		files, _ := fs.Glob(assets.FS, "roles/*.md")
		for _, f := range files {
			text, _ := assets.FS.ReadFile(f)
			if r, err := town.ParseRole(string(text), cfg); err == nil {
				if err := saveRole(ctx, pool, r, "town"); err != nil {
					return err
				}
			}
		}
	}
	rows, err := pool.Query(ctx, `select d.name, d.version, d.body, d.header, coalesce(s.short, '') from town.defs d
		left join town.short_ids s on s.kind = 'role' and s.ref = d.name where d.kind = 'role' and d.state = 'active'`)
	if err != nil {
		return err
	}
	defer rows.Close()
	roles := map[string]town.Role{}
	for rows.Next() {
		var r town.Role
		var header []byte
		if err := rows.Scan(&r.Name, &r.Version, &r.Body, &header, &r.Short); err != nil {
			return err
		}
		body := r.Body
		json.Unmarshal(header, &r)
		r.Body = body
		roles[r.Name] = r
	}
	cfg.Roles = roles
	return rows.Err()
}

// saveRole stores r as the next version of its name, live at once, and retires the one before.
func saveRole(ctx context.Context, pool *pgxpool.Pool, r town.Role, by string) error {
	header, _ := json.Marshal(map[string]any{"about": r.About, "connections": r.Connections, "model": r.Model, "quiet": r.Quiet})
	tx, err := pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	if _, err := tx.Exec(ctx, `update town.defs set state = 'retired' where kind = 'role' and name = $1 and state = 'active'`, r.Name); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `insert into town.defs (kind, name, version, body, header, state, proposed_by, approved_at)
		values ('role', $1, coalesce((select max(version) from town.defs where kind = 'role' and name = $1), 0) + 1, $2, $3, 'active', $4, now())`,
		r.Name, r.Body, header, by); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

// Roles is the live roles, by name.
func (s *Server) Roles() []client.Role {
	out := []client.Role{}
	if s.Town != nil {
		for _, r := range s.Town.Roles {
			out = append(out, client.Role{Name: r.Name, Version: r.Version, Short: r.Short, About: r.About, Connections: r.Connections, Model: r.Model, Quiet: r.Quiet, Body: r.Body})
		}
	}
	slices.SortFunc(out, func(a, b client.Role) int { return strings.Compare(a.Name, b.Name) })
	return out
}

// roleBook is the Roles tab: each live role with its runs and older versions, and the playbooks of
// Town knowledge.
func (s *Server) roleBook(ctx context.Context) ([]client.Role, []client.Playbook, error) {
	roles, books := s.Roles(), []client.Playbook{}
	if s.Town == nil {
		return roles, books, nil
	}
	for i := range roles {
		r := &roles[i]
		s.Pool.QueryRow(ctx, `select count(*) filter (where started_at > now() - interval '7 days'), max(started_at) from town.tasks where profile = $1`,
			r.Name).Scan(&r.Runs7d, &r.LastRun)
		rows, err := s.Pool.Query(ctx, `select version, body from town.defs where kind = 'role' and name = $1 and state = 'retired' order by version desc limit 10`, r.Name)
		if err != nil {
			return nil, nil, err
		}
		for rows.Next() {
			var o client.RoleVersion
			rows.Scan(&o.Version, &o.Body)
			r.Older = append(r.Older, o)
		}
		rows.Close()
	}
	if err := flow.LoadPlaybooks(ctx, inbox.Pgx(s.Pool), s.Town); err != nil {
		return nil, nil, err
	}
	for _, b := range s.Town.Playbooks {
		books = append(books, client.Playbook(b))
	}
	slices.SortFunc(books, func(a, b client.Playbook) int { return strings.Compare(a.ID, b.ID) })
	return roles, books, nil
}

// roleList is GET /v1/roles.
func (s *Server) roleList(w http.ResponseWriter, r *http.Request) {
	s.reply(w, r, http.StatusOK, s.Roles())
}

// roleSet is PUT /v1/roles (your session): {"body": "<the role file>"} becomes the role's next
// version, live at once. DELETE /v1/roles/{name} retires a role.
func (s *Server) roleSet(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	err := errors.New(`body: {"body": "<the role file>"}`)
	if name := r.PathValue("name"); name != "" {
		if _, ok := s.Town.Roles[name]; !ok {
			fail(w, http.StatusNotFound, "no role "+name)
			return
		}
		_, err = s.Pool.Exec(ctx, `update town.defs set state = 'retired' where kind = 'role' and name = $1 and state = 'active'`, name)
	} else {
		var in struct {
			Body string `json:"body"`
		}
		var role town.Role
		if json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<16)).Decode(&in) == nil {
			if role, err = town.ParseRole(in.Body, s.Town); err == nil && role.Name == "worker" { // mayor is the overseer's instructions for the Mayor (plan.MayorRole)
				err = errors.New("worker is the town's own name")
			}
		}
		if err != nil {
			fail(w, http.StatusBadRequest, err.Error())
			return
		}
		err = saveRole(ctx, s.Pool, role, Who(r).Caller)
	}
	if err == nil {
		err = LoadRoles(ctx, s.Pool, s.Town)
	}
	if err != nil {
		fail(w, http.StatusInternalServerError, err.Error())
		return
	}
	s.reply(w, r, http.StatusOK, s.Roles())
}
