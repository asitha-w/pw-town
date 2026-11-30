package api

import (
	"context"
	"encoding/json"
	"net/http"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/asitha-w/pw-town/internal/api/client"
	"github.com/asitha-w/pw-town/internal/town"
)

// SyncConnections makes town.connections the record of town.yaml's connections, at every core
// start (a config change restarts the core). A connection whose tool, target, agreement or never
// list changed has its row revoked and a new one made under a new id; one that is gone is revoked;
// a new label is only written. The table is a record: workers get their agreements from town.yaml.
func SyncConnections(ctx context.Context, pool *pgxpool.Pool, cfg *town.Config) error {
	tx, err := pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	live := []string{}
	for name, c := range cfg.Connections {
		live = append(live, name)
		text, n := c.Terms()
		never, _ := json.Marshal(append([]string{}, n...))
		if _, err := tx.Exec(ctx, `update town.connections set state = 'revoked', revoked_at = now() where name = $1 and state = 'active'
			and (tool, target, agreement, never) is distinct from ($2, $3, $4, $5::jsonb)`, name, c.Tool, c.Context, text, never); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `insert into town.connections (id, name, tool, target, label, agreement, never)
			select 'C' || nextval('town.short_c'), $1, $2, $3, $6, $4, $5::jsonb
			where not exists (select 1 from town.connections where name = $1 and state = 'active')`,
			name, c.Tool, c.Context, text, never, c.Label); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `update town.connections set label = $2 where name = $1 and state = 'active' and label <> $2`, name, c.Label); err != nil {
			return err
		}
	}
	if _, err := tx.Exec(ctx, `update town.connections set state = 'revoked', revoked_at = now() where state = 'active' and name <> all($1)`, live); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `delete from town.health where section = 'connection' and name <> all($1)`, live); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

// Connections is GET /v1/connections and the Connections tab: the active ones by id, then the
// revoked ones, each with the commands recorded under it; an active one with its health.
func (s *Server) Connections(ctx context.Context) ([]client.Connection, error) {
	rows, err := s.Pool.Query(ctx, `select c.id, c.name, c.tool, c.target, c.label, c.agreement, c.never, c.state, c.agreed_at, c.revoked_at,
		count(t.id) filter (where t.started_at > now() - interval '7 days'),
		count(t.id) filter (where t.started_at > now() - interval '7 days' and t.decision = 'refused'), max(t.started_at)
		from town.connections c left join town.tool_calls t on t.connection_id = c.id group by c.id
		order by c.state, substr(c.id, 2)::int limit 200`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []client.Connection{}
	for rows.Next() {
		var c client.Connection
		var never []byte
		if err := rows.Scan(&c.ID, &c.Name, &c.Tool, &c.Target, &c.Label, &c.Agreement, &never, &c.State, &c.AgreedAt, &c.RevokedAt,
			&c.Calls7d, &c.Refused7d, &c.LastCall); err != nil {
			return nil, err
		}
		json.Unmarshal(never, &c.Never)
		out = append(out, c)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	hs, err := s.healthRows(ctx, "connection")
	if err != nil {
		return nil, err
	}
	for i := range out {
		for j := range hs {
			if out[i].State == "active" && hs[j].Name == out[i].Name {
				out[i].Health = &hs[j]
			}
		}
	}
	return out, nil
}

func (s *Server) connections(w http.ResponseWriter, r *http.Request) {
	cs, err := s.Connections(r.Context())
	if err != nil {
		fail(w, http.StatusInternalServerError, err.Error())
		return
	}
	s.reply(w, r, http.StatusOK, cs)
}
