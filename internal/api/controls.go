package api

// The controls: the commands that steer the runtime (pw work stop, pw thread reinvestigate, pw watch
// and pw job fire, pause and resume), each with the session's token. The page shows the command
// that applies to a row in its state (traceControls, scheduleControls) and never runs one: it only
// reads. Each control leaves a town.telemetry record of kind control.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"

	"github.com/dbos-inc/dbos-transact-golang/dbos"
	"github.com/jackc/pgx/v5"

	"github.com/asitha-w/pw-town/internal/api/client"
	"github.com/asitha-w/pw-town/internal/flow"
	"github.com/asitha-w/pw-town/internal/inbox"
	"github.com/asitha-w/pw-town/internal/town"
	"github.com/asitha-w/pw-town/internal/watch"
)

// steered runs a control and records it: its name, the kind of workflow it steers (h returns it)
// and done, refused or failed. The labels hold no id; run is what the control addressed.
func (s *Server) steered(w http.ResponseWriter, r *http.Request, name, run string, h func(http.ResponseWriter) string, note ...string) {
	sw := &statusWriter{ResponseWriter: w, code: http.StatusOK}
	target := h(sw)
	outcome := "done"
	if sw.code >= 500 {
		outcome = "failed"
	} else if sw.code >= 300 {
		outcome = "refused"
	}
	labels := map[string]string{"target": target, "outcome": outcome}
	if len(note) > 0 && note[0] != "" { // the overseer's words for why (pw watch pause --reason): the roll-up keeps no note
		labels["note"] = note[0]
	}
	lj, _ := json.Marshal(labels)
	if _, err := s.Pool.Exec(context.WithoutCancel(r.Context()), `insert into town.telemetry (kind, name, run, labels) values ($1, $2, $3, $4)`,
		flow.TelemetryControl, name, run, lj); err != nil && s.Log != nil {
		s.Log.Warn("control record", "control", name, "err", err)
	}
}

// controlRun is what a pw watch|job control addressed, as its record's run: kind:name when both
// pass a definition's checks, else a fixed word, so no request writes its path into the record.
func controlRun(kind, name string) string {
	if kind == town.WatchKind && watch.ValidName(name) || kind == town.JobKind && town.ValidJobName(name) {
		return kind + ":" + name
	}
	return "invalid"
}

// investigationStop is POST /v1/investigations/{id}/stop: pw work stop. One that waits for a plan
// or for your ok on the Mayor's next round gets the reply "stop" on that wait, and its workflow
// ends it as it ends one with no plan (stopped, no-plan). Any other running investigation ends
// stopped (cancelled) as the kill switch ends each: its tasks fail, its open rows are withdrawn, its
// Thread goes idle, and after commit its workflow is cancelled with its children. An ended one
// whose later look has not started has the look cancelled: the look's intake reads the same row
// under the same lock, finds no later look to make, and starts nothing.
func (s *Server) investigationStop(w http.ResponseWriter, r *http.Request) {
	ctx, id := r.Context(), r.PathValue("id")
	s.steered(w, r, "stop", id, func(w http.ResponseWriter) string {
		var item string
		if s.Pool.QueryRow(ctx, `select id from town.inbox where message = 'plan' and subject = $1 and state = 'open'`, "inv:"+id).Scan(&item) == nil {
			err := pgx.BeginFunc(ctx, s.Pool, func(tx pgx.Tx) error {
				_, err := inbox.Close(ctx, s.dbosCtx(), tx, item, "stop", "session")
				return err
			})
			if err == nil {
				s.reply(w, r, http.StatusOK, map[string]string{"investigation": id, "stopped": flow.WfWork})
				return flow.WfWork
			}
			if !errors.Is(err, inbox.ErrNotOpen) {
				fail(w, http.StatusInternalServerError, err.Error())
				return flow.WfWork
			}
			// the wait was answered a moment ago: the investigation runs on, and is cancelled below
		}
		var cancel []string
		var code int
		var why string
		target := flow.WfWork
		err := pgx.BeginFunc(ctx, s.Pool, func(tx pgx.Tx) error {
			var threadID, reason string
			var open bool
			err := tx.QueryRow(ctx, `select thread_id, outcome is null, coalesce(stop_reason, '') from town.investigations where id = $1
				for update`, id).Scan(&threadID, &open, &reason)
			if errors.Is(err, pgx.ErrNoRows) {
				code, why = http.StatusNotFound, "no investigation "+id
				return nil
			}
			if err != nil || open {
				if err == nil {
					_, err = tx.Exec(ctx, `update town.investigations set outcome = 'stopped', stop_reason = 'cancelled', closed_at = now()
						where id = $1`, id)
				}
				if err == nil {
					cancel, err = endWork(ctx, tx, id, "stopped by the overseer")
				}
				if err == nil {
					_, err = tx.Exec(ctx, `update town.threads set work = 'idle' where id = $1 and not standing`, threadID)
				}
				return err
			}
			if reason != "later" || !s.lookWaits(id) {
				code, why = http.StatusConflict, fmt.Sprintf("investigation %s has ended (%s) and no later look of it waits", id, reason)
				return nil
			}
			target, cancel = flow.WfIntake, []string{id + ".later"}
			_, err = tx.Exec(ctx, `update town.investigations set stop_reason = 'cancelled' where id = $1`, id)
			return err
		})
		switch {
		case err != nil:
			fail(w, http.StatusInternalServerError, err.Error())
		case code != 0:
			fail(w, code, why)
		default:
			s.cancelWorkflows(ctx, cancel)
			s.reply(w, r, http.StatusOK, map[string]string{"investigation": id, "stopped": target})
		}
		return target
	})
}

// lookWaits: the later look of an ended investigation has not started (DBOS holds it delayed or
// queued).
func (s *Server) lookWaits(id string) bool {
	ws, err := dbos.ListWorkflows(s.Core.F.Ctx, dbos.WithFilterWorkflowIDs(id+".later"), dbos.WithFilterStatus(dbos.WorkflowStatusDelayed,
		dbos.WorkflowStatusEnqueued), dbos.WithFilterLoadInput(false), dbos.WithFilterLoadOutput(false))
	return err == nil && len(ws) == 1
}

// defFire is POST /v1/defs/{kind}/{name}/fire: pw watch fire, pw job fire. The schedule fires now
// as at a tick (its unit fire, then the watch's probe or the job's intake). Refused unless the
// watch or job is active and the town runs: a tick would skip.
func (s *Server) defFire(w http.ResponseWriter, r *http.Request) {
	ctx, kind, name := r.Context(), r.PathValue("kind"), r.PathValue("name")
	s.steered(w, r, "fire", controlRun(kind, name), func(w http.ResponseWriter) string {
		if kind != town.WatchKind && kind != town.JobKind {
			fail(w, http.StatusBadRequest, "only a watch or a job has a schedule")
			return flow.WfSchedule
		}
		var active bool
		if err := s.Pool.QueryRow(ctx, `select exists (select 1 from town.defs where kind = $1 and name = $2 and state = 'active')`,
			kind, name).Scan(&active); err != nil {
			fail(w, http.StatusInternalServerError, err.Error())
			return flow.WfSchedule
		}
		if stopped, _ := s.stopFlag(ctx); !active || stopped {
			fail(w, http.StatusConflict, map[bool]string{true: "the town is stopped (pw start)", false: kind + " " + name + " is not active"}[active])
			return flow.WfSchedule
		}
		h, err := dbos.TriggerSchedule[any](s.Core.F.Ctx, kind+":"+name)
		if err != nil {
			fail(w, http.StatusInternalServerError, err.Error())
			return flow.WfSchedule
		}
		s.reply(w, r, http.StatusOK, map[string]string{"run": h.GetWorkflowID()})
		return flow.WfSchedule
	})
}

// scheduleControls are the commands that apply to a schedule row: none for the town's own
// (upkeep); for a watch's or a job's, fire and pause when it is active and the town runs, resume
// when it is paused. defs holds each live version's state by schedule name.
func scheduleControls(sched string, defs map[string]string, stopped bool) []client.Control {
	kind, name, _ := cutSched(sched)
	switch defs[sched] {
	case "active":
		if stopped {
			return []client.Control{client.DefControl("pause", kind, name)}
		}
		return []client.Control{client.DefControl("fire", kind, name), client.DefControl("pause", kind, name)}
	case "paused":
		return []client.Control{client.DefControl("resume", kind, name)}
	}
	return nil
}

func cutSched(sched string) (kind, name string, ok bool) {
	for _, k := range []string{town.WatchKind, town.JobKind} {
		if n, found := strings.CutPrefix(sched, k+":"); found {
			return k, n, true
		}
	}
	return "", "", false
}

// invState is what the trace's controls read of an investigation.
type invState struct {
	Thread, Reason string
	Open           bool
}

// traceControls are the commands that apply to a trace row: on work whose investigation runs, stop;
// on work that failed with its investigation open, reinvestigate (intake resumes it from its
// record); on a later look DBOS still holds, stop of the investigation it follows. Other rows have
// none: a tick, a probe or an intake cut off midway could leave rows no workflow serves.
func traceControls(row client.TraceRow, invs map[string]invState) []client.Control {
	switch {
	case row.Name == flow.WfWork && invs[row.ID].Open && slices.Contains([]string{"error", "max_recovery_attempts_exceeded"}, row.Status):
		return []client.Control{client.ReinvestigateControl(invs[row.ID].Thread)}
	case row.Name == flow.WfWork && invs[row.ID].Open && slices.Contains([]string{"pending", "enqueued", "delayed"}, row.Status):
		return []client.Control{client.StopControl(row.ID)}
	case row.Name == flow.WfIntake && (row.Status == "delayed" || row.Status == "enqueued"):
		if prev, ok := strings.CutSuffix(row.ID, ".later"); ok && invs[prev].Reason == "later" {
			return []client.Control{client.StopControl(prev)}
		}
	}
	return nil
}
