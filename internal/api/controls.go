package api

// The controls: the commands that steer the runtime (pw work stop, pw watch and pw job fire, pause
// and resume), each with the session's token. Each control leaves a town.record record of kind
// control.

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"

	"github.com/dbos-inc/dbos-transact-golang/dbos"

	"github.com/asitha-w/pw-town/internal/flow"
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
	if _, err := s.Pool.Exec(context.WithoutCancel(r.Context()), `insert into town.record (kind, name, run, labels) values ($1, $2, $3, $4)`,
		flow.RecordControl, name, run, lj); err != nil && s.Log != nil {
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

// defFire is POST /v1/defs/{kind}/{name}/fire: pw watch fire, pw job fire. The schedule fires now
// as at a tick (its unit fire, then the watch's probe or the job's Work). Refused unless the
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
		if !active || s.stopSetting(ctx) != nil {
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

// workStop is POST /v1/work/{id}/stop (pw work stop): the Work is cancelled with its runs, its
// waits leave the inbox, and it ends stopped.
func (s *Server) workStop(w http.ResponseWriter, r *http.Request) {
	s.steered(w, r, "stop", "work", func(w http.ResponseWriter) string {
		id, ok := s.workRef(r.Context(), r.PathValue("id"))
		if !ok {
			fail(w, http.StatusNotFound, "no running Work "+r.PathValue("id"))
			return flow.WfWork
		}
		switch err := s.Core.StopWork(r.Context(), id); {
		case errors.Is(err, flow.ErrNoWorkflow):
			fail(w, http.StatusNotFound, "no running Work "+r.PathValue("id"))
		case err != nil:
			fail(w, http.StatusInternalServerError, err.Error())
		default:
			s.reply(w, r, http.StatusOK, map[string]string{"work": id, "state": "stopped"})
		}
		return flow.WfWork
	})
}
