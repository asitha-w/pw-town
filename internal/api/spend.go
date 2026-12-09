package api

// Spend and the kill switch: pw stop and pw start. The checks before new work
// starts are flow.Core.Halt (investigations) and notStopped (tool calls); watch ticks skip while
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

// stop is POST /v1/stop {all}: the kill switch. In one transaction the flag is set, every running
// investigation ends (stopped, kill-switch; its Thread back to open) and every running or parked
// agent task fails cancelled, so its token stops working; after commit their workflows are
// cancelled, and each runner kills its claude at its next progress post. With all, your
// session's own tool calls are refused too.
func (s *Server) stop(w http.ResponseWriter, r *http.Request) {
	var in struct {
		All bool `json:"all"`
	}
	json.NewDecoder(r.Body).Decode(&in)
	ctx, p := r.Context(), Who(r)
	val, _ := json.Marshal(map[string]any{"all": in.All})
	var cancel []string
	var invs int
	err := pgx.BeginFunc(ctx, s.Pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `insert into town.defs (kind, name, version, doc, by) values ('setting', 'stopped', 1, $1, $2)
			on conflict (kind, name, version) do update set doc = $1, by = $2, at = now()`, val, p.Caller); err != nil {
			return err
		}
		rows, err := tx.Query(ctx, `update town.investigations set outcome = 'stopped', stop_reason = $1, closed_at = now()
			where outcome is null returning id, thread_id`, flow.HaltKill)
		if err != nil {
			return err
		}
		type it struct{ id, threadID string }
		list, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (it, error) {
			var x it
			return x, row.Scan(&x.id, &x.threadID)
		})
		if err != nil {
			return err
		}
		for _, x := range list {
			ids, err := endWork(ctx, tx, x.id, "the town was stopped")
			if err != nil {
				return err
			}
			cancel = append(cancel, ids...)
			if _, err := tx.Exec(ctx, `update town.threads set work = 'idle' where id = $1 and not standing`, x.threadID); err != nil {
				return err
			}
		}
		invs = len(list)
		rows, err = tx.Query(ctx, `update town.tasks set state = 'failed', fail_reason = 'cancelled', ended_at = now()
			where kind = 'step' and state in ('running', 'parked') returning id`)
		if err != nil {
			return err
		}
		more, err := pgx.CollectRows(rows, pgx.RowTo[string])
		cancel = append(cancel, more...)
		return err
	})
	if err != nil {
		fail(w, http.StatusInternalServerError, err.Error())
		return
	}
	s.cancelWorkflows(ctx, cancel)
	s.reply(w, r, http.StatusOK, map[string]any{"stopped": true, "all": in.All, "investigations": invs, "cancelled": len(cancel)})
}

// start is POST /v1/start: the kill switch off. Investigations it stopped stay stopped
// (pw thread reinvestigate starts a new one); watch ticks run again.
func (s *Server) start(w http.ResponseWriter, r *http.Request) {
	if _, err := s.Pool.Exec(r.Context(), `delete from town.defs where kind = 'setting' and name = 'stopped'`); err != nil {
		fail(w, http.StatusInternalServerError, err.Error())
		return
	}
	s.reply(w, r, http.StatusOK, map[string]any{"stopped": false})
}

// Spend and SpendDay are the wire types (package client).
type (
	Spend    = client.Spend
	SpendDay = client.SpendDay
)

// clear is POST /v1/clear (your session): the town's work state goes, what you set up stays. Gone:
// inbox items, Threads (the town's own health and watch Threads stay, emptied), investigations with
// their plans and tasks, what each watch last saw (so a finding that still holds opens a Thread
// again) and its backoff, and the ids of runs and investigations. Kept: Town knowledge, roles, agreements, watches and
// their versions, settings, town.record. Only while the town is stopped, so
// nothing is running; {"yes": false} only counts.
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
	keep := `key = 'town/health' or key like 'watch/%'`
	out := map[string]int64{}
	err := pgx.BeginFunc(ctx, s.Pool, func(tx pgx.Tx) error {
		for _, q := range [][2]string{{"inbox items", `delete from town.inbox`}, {"tasks", `delete from town.tasks`},
			{"plans", `delete from town.plans`}, {"investigations", `delete from town.investigations`},
			{"threads", `delete from town.threads where not (` + keep + `)`},
			{"watch backoffs", `update town.defs set live = live - 'failures' - 'delay_s' - 'until' where kind = 'watch' and live ? 'failures'`},
			{"watch runs", `delete from town.watch_runs`},
			{"ids", `delete from town.enums where set = 'id' and (value like 'run-%' or value like 'investigation-%')`}} {
			tag, err := tx.Exec(ctx, q[1])
			if err != nil {
				return fmt.Errorf("%s: %w", q[0], err)
			}
			out[q[0]] = tag.RowsAffected()
		}
		if _, err := tx.Exec(ctx, `update town.threads set work = 'idle', answer = null, gone_at = null, seen_at = null, seen_by = null where `+keep); err != nil {
			return err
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
	s.reply(w, r, http.StatusOK, out)
}

var errDryRun = errors.New("counted only")
