package api

import (
	"context"
	"encoding/json"
	"net/http"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/asitha-w/pw-town/internal/api/client"
)

// keepReports is how many health reports the town keeps.
const keepReports = 200

// healthReport is POST /v1/health: one run of the Doctor, from pw doctor or a local runner. Each
// line replaces that check's row in town.health; a run that checked the town also drops the town
// checks it no longer has (a watch that failed and is gone). The run is kept as a report, except
// one made before a watch's tick in which nothing failed and nothing was repaired: a quiet tick
// leaves no report.
func (s *Server) healthReport(w http.ResponseWriter, r *http.Request) {
	var in client.HealthReport
	if json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(&in) != nil || in.Cause == "" || len(in.Lines) == 0 {
		fail(w, http.StatusBadRequest, `body: {"cause", "state", "lines": [{"section", "name", "ok", ...}]}`)
		return
	}
	ctx := r.Context()
	quietTick := strings.HasPrefix(in.Cause, "watch:") && in.Failing == 0 && in.Repaired == 0
	err := pgx.BeginFunc(ctx, s.Pool, func(tx pgx.Tx) error {
		var townNames []string
		for _, line := range in.Lines {
			if line.Section == "town" {
				townNames = append(townNames, line.Name)
			}
			if _, err := tx.Exec(ctx, `insert into town.health (section, name, ok, severity, detail, fix, repair, ok_at)
				values ($1, $2, $3, $4, $5, $6, nullif($7, ''), case when $3 then now() end)
				on conflict (section, name) do update set ok = $3, severity = $4, detail = $5, fix = $6, repair = nullif($7, ''),
				checked_at = now(), ok_at = case when $3 then now() else town.health.ok_at end`,
				line.Section, line.Name, line.OK, line.Severity, line.Detail, line.Fix, line.Repair); err != nil {
				return err
			}
		}
		if len(townNames) > 0 {
			if _, err := tx.Exec(ctx, `delete from town.health where section = 'town' and name <> all($1)`, townNames); err != nil {
				return err
			}
		}
		if quietTick {
			return nil
		}
		lines, _ := json.Marshal(in.Lines)
		if err := tx.QueryRow(ctx, `insert into town.health_reports (id, cause, state, checks, failing, repaired, lines)
			values ('H' || nextval('town.short_h'), $1, $2, $3, $4, $5, $6) returning id`,
			in.Cause, in.State, in.Checks, in.Failing, in.Repaired, lines).Scan(&in.ID); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `delete from town.health_reports where id not in (select id from town.health_reports order by at desc limit $1)`, keepReports)
		return err
	})
	if err != nil {
		fail(w, http.StatusBadRequest, err.Error())
		return
	}
	s.reply(w, r, http.StatusOK, map[string]string{"id": in.ID})
}

// healthRows are the checks of one section as they last went, the failing ones first.
func (s *Server) healthRows(ctx context.Context, section string) ([]client.Health, error) {
	return collect[client.Health](ctx, s, `select section, name, ok, severity, detail, fix, coalesce(repair, ''), checked_at, ok_at
		from town.health where section = $1 order by ok, name`, section)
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
	rows, err := s.Pool.Query(ctx, `select id, at, cause, state, checks, failing, repaired, lines from town.health_reports order by at desc limit 30`)
	if err != nil {
		return p, err
	}
	p.Reports, err = pgx.CollectRows(rows, func(row pgx.CollectableRow) (client.HealthReport, error) {
		var r client.HealthReport
		var lines []byte
		err := row.Scan(&r.ID, &r.At, &r.Cause, &r.State, &r.Checks, &r.Failing, &r.Repaired, &lines)
		json.Unmarshal(lines, &r.Lines)
		return r, err
	})
	if p.Reports == nil {
		p.Reports = []client.HealthReport{}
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
