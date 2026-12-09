package api

// Spend and the kill switch: pw stop and pw start. The checks before new work
// starts are flow.Core.Halt (a Work's runs) and notStopped (tool calls); watch ticks skip while
// the town is stopped.

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"

	"github.com/jackc/pgx/v5"

	"github.com/asitha-w/pw-town/internal/api/client"
	"github.com/asitha-w/pw-town/internal/flow"
)

// stop is POST /v1/stop {all}: the kill switch. The flag is set, then every agent run queued or
// running is cancelled, and each runner kills its claude at its next progress post. The Works stay:
// each holds at its next gate (no new run starts) and goes on after pw start, running again the steps
// whose runs were cancelled. With all, your session's own tool calls are refused too.
func (s *Server) stop(w http.ResponseWriter, r *http.Request) {
	var in struct {
		All bool `json:"all"`
	}
	json.NewDecoder(r.Body).Decode(&in)
	ctx, p := r.Context(), Who(r)
	s.steered(w, r, "stop", "town", func(w http.ResponseWriter) string {
		val, _ := json.Marshal(map[string]any{"all": in.All})
		if _, err := s.Pool.Exec(ctx, `insert into town.defs (kind, name, version, doc, by) values ('setting', 'stopped', 1, $1, $2)
			on conflict (kind, name, version) do update set doc = $1, by = $2, at = now()`, val, p.Caller); err != nil {
			fail(w, http.StatusInternalServerError, err.Error())
			return "town"
		}
		n, err := s.Core.StopRuns(ctx)
		if err != nil {
			fail(w, http.StatusInternalServerError, err.Error())
			return "town"
		}
		var works int
		s.Pool.QueryRow(ctx, `select count(*) from town.work`).Scan(&works)
		s.reply(w, r, http.StatusOK, map[string]any{"stopped": true, "all": in.All, "runs": n, "works": works})
		return "town"
	})
}

// start is POST /v1/start: the kill switch off. Every live Work is woken and goes on where it held;
// watch ticks run again.
func (s *Server) start(w http.ResponseWriter, r *http.Request) {
	s.steered(w, r, "start", "town", func(w http.ResponseWriter) string {
		if _, err := s.Pool.Exec(r.Context(), `delete from town.defs where kind = 'setting' and name = 'stopped'`); err != nil {
			fail(w, http.StatusInternalServerError, err.Error())
		} else if err := s.Core.Wake(r.Context()); err != nil {
			fail(w, http.StatusInternalServerError, err.Error())
		} else {
			s.reply(w, r, http.StatusOK, map[string]any{"stopped": false})
		}
		return "town"
	})
}

// Spend and SpendDay are the wire types (package client).
type (
	Spend    = client.Spend
	SpendDay = client.SpendDay
)

// clear is POST /v1/clear (your session): the town's work state goes, what you set up stays. Gone:
// the Works (each stopped as pw work stop does: its record stays), each watch's backoff, and the ids
// of Works, runs and items. Kept: Town knowledge, roles, agreements, watches and their versions, settings,
// town.record. Only while the town is stopped, so nothing is running; {"yes": false} only counts.
func (s *Server) clear(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Yes bool `json:"yes"`
	}
	json.NewDecoder(r.Body).Decode(&in)
	ctx := r.Context()
	if s.stopSetting(ctx) == nil && in.Yes {
		fail(w, http.StatusConflict, "stop the town first (pw stop), so nothing is running; then pw clear --yes, then pw start")
		return
	}
	out := map[string]int64{}
	if in.Yes && s.Core != nil {
		rows, err := s.Pool.Query(ctx, `select id from town.work`)
		var ids []string
		if err == nil {
			ids, err = pgx.CollectRows(rows, pgx.RowTo[string])
		}
		for _, id := range ids {
			if err == nil || errors.Is(err, flow.ErrNoWorkflow) {
				err = s.Core.StopWork(ctx, id)
			}
		}
		if err != nil && !errors.Is(err, flow.ErrNoWorkflow) {
			fail(w, http.StatusInternalServerError, err.Error())
			return
		}
		out["works"] = int64(len(ids))
	}
	err := pgx.BeginFunc(ctx, s.Pool, func(tx pgx.Tx) error {
		for _, q := range [][2]string{{"works", `delete from town.work`},
			{"watch backoffs", `update town.defs set live = live - 'failures' - 'delay_s' - 'until' where kind = 'watch' and live ? 'failures'`},
			{"ids", `delete from town.enums where set = 'id' and value ~ '^(work|run|item)-'`}} {
			tag, err := tx.Exec(ctx, q[1])
			if err != nil {
				return fmt.Errorf("%s: %w", q[0], err)
			}
			out[q[0]] += tag.RowsAffected()
		}
		if !in.Yes {
			return errDryRun
		}
		return nil
	})
	if err != nil && err != errDryRun {
		fail(w, http.StatusInternalServerError, err.Error())
		return
	}
	if in.Yes && s.Core != nil {
		s.Core.Waits.Forget()
	}
	s.reply(w, r, http.StatusOK, out)
}

var errDryRun = errors.New("counted only")
