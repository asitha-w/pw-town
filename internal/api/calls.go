package api

import (
	"context"
	"encoding/json"
	"net/http"
	"path"
	"slices"

	"github.com/asitha-w/pw-town/internal/api/client"
	"github.com/asitha-w/pw-town/internal/flow"
	"github.com/asitha-w/pw-town/internal/town"
	"github.com/dbos-inc/dbos-transact-golang/dbos"
	"github.com/jackc/pgx/v5"
)

// CallWait is how long a request waits for a brokered command before it answers "running": no
// longer than any handler holds a request (client.MaxWait), which the client's timeout is built on.
var CallWait = client.MaxWait

// callStart is POST /v1/calls: the broker. Who asks comes from the token: the session holds every
// connection, a run the connections of its step (its uses). The core checks, records and runs the
// call (flow.Core.call) and answers when it ends, or as running after CallWait.
func (s *Server) callStart(w http.ResponseWriter, r *http.Request) {
	var in client.Call
	if json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(&in) != nil || in.Tool == "" {
		fail(w, http.StatusBadRequest, `body: {"tool", "argv", "connection", "reason", "folder", "timeout_s"}`)
		return
	}
	p := Who(r)
	ci := flow.CallIn{ID: flow.NewCallID(), By: "session", Run: "session", Connection: in.Connection, Argv: append([]string{in.Tool}, in.Argv...),
		Reason: in.Reason, TimeoutS: min(max(in.TimeoutS, 1), 600)}
	if in.TimeoutS == 0 {
		ci.TimeoutS = 60
	}
	if p.Caller == Run {
		ci.By, ci.Run, ci.Work, ci.Uses = p.Kind, p.Run, p.Work, p.Uses
		if p.Kind == "worker" || p.Kind == "citizen" {
			ci.Folder, ci.WorkFolder = path.Clean("/" + in.Folder)[1:], town.RunFolder(p.Run, s.runToken(p.Run), "work")
		}
	}
	if err := s.Core.StartCall(ci); err != nil {
		fail(w, http.StatusInternalServerError, err.Error())
		return
	}
	s.awaitCall(w, r, ci.ID)
}

// callGet is GET /v1/calls/{id}: a call that was still running, waited for again. A run may ask
// only for its own calls.
func (s *Server) callGet(w http.ResponseWriter, r *http.Request) {
	id, p := r.PathValue("id"), Who(r)
	var run string
	if s.Pool.QueryRow(r.Context(), `select run from town.record where kind = $1 and labels->>'call' = $2`, flow.RecordCall, id).Scan(&run) != nil ||
		p.Caller == Run && run != p.Run {
		fail(w, http.StatusNotFound, "no call "+id+" of yours")
		return
	}
	s.awaitCall(w, r, id)
}

func (s *Server) awaitCall(w http.ResponseWriter, r *http.Request, id string) {
	out, _, err := s.Core.AwaitCall(id, CallWait)
	if err != nil {
		fail(w, http.StatusInternalServerError, err.Error())
		return
	}
	if out.State == "running" {
		out.Rule = s.waitingFor(r.Context(), id)
	}
	s.reply(w, r, http.StatusOK, client.Call{ID: id, Connection: out.Connection, State: out.State, Rule: out.Rule, ExitCode: out.ExitCode,
		Stdout: out.Stdout, Stderr: out.Stderr, Runner: out.Runner})
}

// stopSetting is the kill switch (the setting stopped): who set it, since when, and whether it stops
// your session's calls too; nil while the town runs.
func (s *Server) stopSetting(ctx context.Context) *client.Stopped {
	var st client.Stopped
	if s.Pool.QueryRow(ctx, `select by, at, coalesce((doc->>'all')::boolean, false) from town.defs
		where kind = 'setting' and name = 'stopped'`).Scan(&st.By, &st.Since, &st.All) != nil {
		return nil
	}
	return &st
}

// heartbeat is POST /v1/runners/heartbeat: the runner's defs row, named by its executor id. A beat that
// declares nothing new (doc) changes live only: no new version, no change notice. A runner's
// credential beats as its own runner of town.yaml, whatever its body says; the shared runner token
// only as a local or docker runner of town.yaml and one of its executor ids.
func (s *Server) heartbeat(w http.ResponseWriter, r *http.Request) {
	var hb client.Heartbeat
	err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<16)).Decode(&hb)
	if Who(r).Runner != "" {
		tr, ok := s.selfRunner(w, r)
		if !ok {
			return
		}
		hb.ID, hb.Name, hb.Where, hb.Serves = tr.Name, tr.Name, tr.Where, tr.Serves
		if len(tr.ExecutorIDs) > 0 {
			hb.ID = tr.ExecutorIDs[0]
		}
	}
	if err != nil || hb.ID == "" || hb.Name == "" {
		fail(w, http.StatusBadRequest, "a heartbeat needs id and name")
		return
	} else if Who(r).Runner == "" && !slices.ContainsFunc(s.Town.Runners, func(tr town.Runner) bool {
		return tr.Name == hb.Name && tr.Where != "remote" && slices.Contains(tr.ExecutorIDs, hb.ID)
	}) {
		// the shared runner token beats only for a local or docker runner of town.yaml, as one of its executors
		fail(w, http.StatusForbidden, "runner "+hb.Name+" with executor "+hb.ID+" is not a local or docker runner of town.yaml")
		return
	}
	_, err = s.Pool.Exec(r.Context(), `insert into town.defs (kind, name, version, doc, live, by)
		values ('runner', $1, 1, jsonb_build_object('name', $2::text, 'place', $3::text, 'serves', $4::text[]),
			jsonb_build_object('version', $5::text, 'started_at', $6::timestamptz, 'seen', now()), $2)
		on conflict (kind, name, version) do update set doc = excluded.doc, live = excluded.live`,
		hb.ID, hb.Name, hb.Where, hb.Serves, hb.Version, hb.StartedAt)
	if err != nil {
		fail(w, http.StatusBadRequest, err.Error())
		return
	}
	s.reply(w, r, http.StatusOK, map[string]bool{"ok": true})
}

// collect runs sql and scans each row into T by position.
func collect[T any](ctx context.Context, s *Server, sql string, args ...any) ([]T, error) {
	rows, err := s.Pool.Query(ctx, sql, args...)
	if err != nil {
		return nil, err
	}
	out, err := pgx.CollectRows(rows, pgx.RowToStructByPos[T])
	if out == nil {
		out = []T{}
	}
	return out, err
}

func (s *Server) dbosCtx() dbos.Context {
	if s.Core == nil || s.Core.F == nil {
		return nil
	}
	return s.Core.F.Ctx
}
