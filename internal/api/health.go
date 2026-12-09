package api

import (
	"context"
	"encoding/json"
	"net/http"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/asitha-w/pw-town/internal/api/client"
	"github.com/asitha-w/pw-town/internal/flow"
)

// healthReport is POST /v1/health: one round of the Doctor, from pw doctor or a local runner. Each
// line is a check record; the round is a health record, except one made before a watch's tick in
// which nothing failed and nothing was repaired: a quiet tick leaves no report. All of a round's
// records carry one time (one transaction), which is how the town's checks of the newest round that
// checked the town are told from older ones.
func (s *Server) healthReport(w http.ResponseWriter, r *http.Request) {
	var in client.HealthReport
	if json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(&in) != nil || in.Cause == "" || len(in.Lines) == 0 {
		fail(w, http.StatusBadRequest, `body: {"cause", "state", "lines": [{"section", "name", "ok", ...}]}`)
		return
	}
	ctx := r.Context()
	quietTick := strings.HasPrefix(in.Cause, "watch:") && in.Failing == 0 && in.Repaired == 0
	err := pgx.BeginFunc(ctx, s.Pool, func(tx pgx.Tx) error {
		for _, line := range in.Lines {
			if _, err := tx.Exec(ctx, `insert into town.record (kind, name, labels, body) values ($1, $2,
				jsonb_strip_nulls(jsonb_build_object('section', $3::text, 'ok', $4::text, 'severity', nullif($5, ''), 'cause', $8::text)),
				jsonb_strip_nulls(jsonb_build_object('detail', $6::text, 'fix', nullif($7, ''), 'repair', nullif($9, ''))))`,
				flow.RecordCheck, line.Name, line.Section, map[bool]string{true: "yes", false: "no"}[line.OK], line.Severity, line.Detail,
				line.Fix, in.Cause, line.Repair); err != nil {
				return err
			}
		}
		if quietTick {
			return nil
		}
		lines, _ := json.Marshal(in.Lines)
		return tx.QueryRow(ctx, `insert into town.record (kind, name, labels, measures, body) values ($1, $2, jsonb_build_object('state', $3::text),
			jsonb_build_object('checks', $4::int, 'failing', $5::int, 'repaired', $6::int), jsonb_build_object('lines', $7::jsonb))
			returning 'record-' || id`, flow.RecordHealth, in.Cause, in.State, in.Checks, in.Failing, in.Repaired, lines).Scan(&in.ID)
	})
	if err != nil {
		fail(w, http.StatusBadRequest, err.Error())
		return
	}
	s.reply(w, r, http.StatusOK, map[string]string{"id": in.ID})
}

// healthRows are the checks of one section as they last went, the failing ones first: a town check
// of the newest round that checked the town, a check of each active connection. What a check saw
// is shown masked.
func (s *Server) healthRows(ctx context.Context, section string) ([]client.Health, error) {
	hs, err := collect[client.Health](ctx, s, `select * from (select distinct on (r.name) r.labels->>'section', r.name, r.labels->>'ok' = 'yes',
		coalesce(r.labels->>'severity', ''), coalesce(r.body->>'detail', ''), coalesce(r.body->>'fix', ''), coalesce(r.body->>'repair', ''), r.at,
		(select max(o.at) from town.record o where o.kind = r.kind and o.name = r.name and o.labels->>'section' = $1 and o.labels->>'ok' = 'yes')
		from town.record r where r.kind = $2 and r.labels->>'section' = $1
		and ($1 <> 'town' or r.at = (select max(at) from town.record where kind = $2 and labels->>'section' = 'town'))
		and ($1 <> 'connection' or r.name in (select name from town.connections where state = 'active'))
		order by r.name, r.at desc, r.id desc) x order by 3, 2`, section, flow.RecordCheck)
	for i := range hs {
		hs[i].Detail, hs[i].Fix = masked(hs[i].Detail), masked(hs[i].Fix)
	}
	return hs, err
}

// Health is GET /v1/health and the Health tab: the town's state, each check as it last went, and
// the last reports. The state is that of the checks now: unknown until the Doctor has run.
func (s *Server) Health(ctx context.Context) (client.HealthPage, error) {
	p := client.HealthPage{State: "unknown"}
	var err error
	if p.Town, err = s.healthRows(ctx, "town"); err != nil {
		return p, err
	}
	if p.Conns, err = s.healthRows(ctx, "connection"); err != nil {
		return p, err
	}
	for _, line := range slices.Concat(p.Town, p.Conns) {
		if p.At == nil || line.CheckedAt.After(*p.At) {
			p.At = &line.CheckedAt
		}
		switch {
		case !line.OK && line.Severity == "broken":
			p.State = "broken"
		case !line.OK && p.State != "broken":
			p.State = "degraded"
		case p.State == "unknown":
			p.State = "healthy"
		}
	}
	// a report's lines are its body: none once upkeep has cleared it
	p.Reports, err = collect[client.HealthReport](ctx, s, `select 'record-' || id, at, name, labels->>'state', (measures->>'checks')::int,
		(measures->>'failing')::int, (measures->>'repaired')::int, body->'lines' from town.record where kind = $1 order by at desc limit 30`, flow.RecordHealth)
	for _, r := range p.Reports {
		for i := range r.Lines {
			r.Lines[i].Detail, r.Lines[i].Fix = masked(r.Lines[i].Detail), masked(r.Lines[i].Fix)
		}
	}
	return p, err
}

func (s *Server) healthPage(w http.ResponseWriter, r *http.Request) {
	p, err := s.Health(r.Context())
	if err != nil {
		fail(w, http.StatusInternalServerError, err.Error())
		return
	}
	s.reply(w, r, http.StatusOK, p)
}
