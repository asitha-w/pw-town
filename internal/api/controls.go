package api

// The controls: the commands that steer the runtime (pw end, say and again; pw fire,
// pause and resume of a watch or a job), each with the session's token. Each control leaves a town.record record of kind
// control.

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"

	"github.com/dbos-inc/dbos-transact-golang/dbos"

	"github.com/asitha-w/pw-town/internal/flow"
	"github.com/asitha-w/pw-town/internal/town"
	"github.com/asitha-w/pw-town/internal/watch"
)

// steered runs a control and records it: its name, the kind of workflow it steers (h returns it)
// and done, refused or failed. The labels hold no id; run is what the control addressed.
func (s *Server) steered(w http.ResponseWriter, r *http.Request, name, run string, h func(http.ResponseWriter) string, note ...string) {
	s.steer(w, r, name, run, func(w http.ResponseWriter) (string, ctl) { return h(w), ctl{} }, note...)
}

// ctl is what a control adds to its record: the Work it steered and labels of its own (pw again:
// the playbook and version the Work ran on, so the miss counts against them).
type ctl struct {
	work   string
	labels map[string]string
}

// steer is steered for a control whose record names a Work.
func (s *Server) steer(w http.ResponseWriter, r *http.Request, name, run string, h func(http.ResponseWriter) (string, ctl), note ...string) {
	sw := &statusWriter{ResponseWriter: w, code: http.StatusOK}
	target, c := h(sw)
	outcome := "done"
	if sw.code >= 500 {
		outcome = "failed"
	} else if sw.code >= 300 {
		outcome = "refused"
	}
	labels := map[string]string{"target": target, "outcome": outcome}
	for k, v := range c.labels {
		if v != "" {
			labels[k] = v
		}
	}
	if len(note) > 0 && note[0] != "" { // the overseer's words for why (pw pause --reason): the roll-up keeps no note
		labels["note"] = note[0]
	}
	lj, _ := json.Marshal(labels)
	if _, err := s.Pool.Exec(context.WithoutCancel(r.Context()), `insert into town.record (kind, name, run, work, labels) values ($1, $2, $3, nullif($4, ''), $5)`,
		flow.RecordControl, name, run, c.work, lj); err != nil && s.Log != nil {
		s.Log.Warn("control record", "control", name, "err", err)
	}
}

// controlRun is what a control of a watch or a job addressed, as its record's run: kind:name when both
// pass a definition's checks, else a fixed word, so no request writes its path into the record.
func controlRun(kind, name string) string {
	if kind == town.WatchKind && watch.ValidName(name) || kind == town.JobKind && town.ValidJobName(name) {
		return kind + ":" + name
	}
	return "invalid"
}

// defFire is POST /v1/defs/{kind}/{name}/fire: pw fire. The schedule fires now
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

// workStop is POST /v1/work/{id}/stop (pw end): the Work is cancelled with its runs, its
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

// words reads {text} for say and again: 1 to 2000 characters.
func words(w http.ResponseWriter, r *http.Request) (string, bool) {
	var in struct {
		Text string `json:"text"`
	}
	if json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<16)).Decode(&in) != nil || strings.TrimSpace(in.Text) == "" || len(in.Text) > 2000 {
		fail(w, http.StatusBadRequest, `body: {"text": 1-2000 chars}`)
		return "", false
	}
	return strings.TrimSpace(in.Text), true
}

// workSay is POST /v1/work/{id}/say {text} (pw say): words for a live Work, kept on its state
// and read by it before its next round and while it waits; its Mayor reads them.
func (s *Server) workSay(w http.ResponseWriter, r *http.Request) {
	s.steered(w, r, "say", "work", func(w http.ResponseWriter) string {
		text, ok := words(w, r)
		if !ok {
			return flow.WfWork
		}
		id, ok := s.workRef(r.Context(), r.PathValue("id"))
		if !ok {
			fail(w, http.StatusNotFound, "no running Work "+r.PathValue("id")+" (a finished one is sent back with pw again)")
			return flow.WfWork
		}
		if err := s.Core.Say(r.Context(), id, text); err != nil {
			fail(w, map[bool]int{true: http.StatusNotFound, false: http.StatusInternalServerError}[errors.Is(err, flow.ErrNotLive)], err.Error())
			return flow.WfWork
		}
		s.reply(w, r, http.StatusOK, map[string]string{"work": id, "state": "said"})
		return flow.WfWork
	})
}

// workAgain is POST /v1/work/{id}/again {text} (pw again): a finished Work starts again on its
// key with the words; a live one waiting on done works another round with them. 409 for a Work
// that is working, or a finished one whose key has a live Work: say it to that one. Done, it is a
// miss of the playbook version the Work ran on: its record names the Work, the playbook and the
// version (flow.Standing counts it).
func (s *Server) workAgain(w http.ResponseWriter, r *http.Request) {
	s.steer(w, r, "again", "work", func(w http.ResponseWriter) (string, ctl) {
		text, ok := words(w, r)
		if !ok {
			return flow.WfWork, ctl{}
		}
		var id string
		if s.Pool.QueryRow(r.Context(), `select coalesce((select ref from town.enums where set = 'id' and value = lower($1)), $1)`,
			r.PathValue("id")).Scan(&id) != nil {
			id = r.PathValue("id")
		}
		pb, v := s.Core.RanOn(r.Context(), id)
		again, err := s.Core.Again(r.Context(), id, text)
		var short string
		s.Pool.QueryRow(r.Context(), `select coalesce(town.id_of('work', $1), $1)`, again).Scan(&short)
		switch {
		case errors.Is(err, flow.ErrNoWorkflow):
			fail(w, http.StatusNotFound, "no Work "+r.PathValue("id"))
		case errors.Is(err, flow.ErrBusy):
			fail(w, http.StatusConflict, short+" is working: say it with pw say "+short)
		case err != nil:
			fail(w, http.StatusInternalServerError, err.Error())
		default:
			s.reply(w, r, http.StatusOK, map[string]string{"work": short, "ref": again})
		}
		return flow.WfWork, ctl{work: id, labels: map[string]string{"playbook": pb, "version": v}}
	})
}
