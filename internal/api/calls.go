package api

import (
	"context"
	"encoding/json"
	"net/http"
	"path"
	"slices"
	"strings"

	"github.com/asitha-w/pw-town/internal/api/client"
	"github.com/asitha-w/pw-town/internal/flow"
	"github.com/asitha-w/pw-town/internal/runes"
	"github.com/dbos-inc/dbos-transact-golang/dbos"
	"github.com/jackc/pgx/v5"
)

// callRecord is POST /v1/calls/record: one command run with the town's connections on the overseer's
// machine, or stopped by a connection's never list. A worker's hook reports each Bash command of its
// step; its connection is the step's connection whose tool the command runs (for kubectl and gcx, the one whose
// context it names), and a command of no connection is recorded without one. pw x reports the call it
// ran, with the connection it ran as.
func (s *Server) callRecord(w http.ResponseWriter, r *http.Request) {
	var in client.RanCommand
	words := []string{}
	if json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(&in) == nil {
		words = strings.Fields(in.Command)
	}
	if !strings.HasPrefix(in.ID, "call-") || len(words) == 0 {
		fail(w, http.StatusBadRequest, `body: {"id": "call-...", "command", "stdout", "never"}`)
		return
	}
	ctx, p := r.Context(), Who(r)
	by, kind, reason := "session", "session", in.Reason
	var connection *string
	if _, ok := s.Town.Connections[in.Connection]; ok && p.Caller == Session {
		connection = &in.Connection
	}
	if p.Caller == Run {
		by, kind, reason = p.Run, p.Kind, "in the worker's shell"
		for _, u := range p.Uses {
			cn := s.Town.Connections[u]
			runs := slices.Contains(words, cn.Tool) || (cn.Tool == "gh" && slices.Contains(words, "git"))
			if runs && (connection == nil || (cn.Context != "" && slices.Contains(words, cn.Context))) {
				connection = &u
			}
		}
	}
	rule := ""
	if in.Never != "" {
		rule = "never: " + in.Never
	}
	body, _ := json.Marshal(map[string]any{"tool": path.Base(words[0]), "argv": words[1:], "reason": reason, "rule": rule, "exit_code": in.ExitCode,
		"stdout": runes.Cut(in.Stdout, 64<<10, "…"), "stderr": runes.Cut(in.Stderr, 16<<10, "…")})
	// the call's record, once per call id (the hook may report a call again); its labels carry the
	// agreement in force (town.connections.id) and the names the Trends count by
	if _, err := s.Pool.Exec(ctx, `insert into town.record (kind, name, run, work, labels, body)
		select $1, $2, $3, nullif($9, ''), jsonb_strip_nulls(jsonb_build_object('call', $6::text, 'connection', $4::text, 'agreement',
			(select id from town.connections c where c.name = $4 and c.state = 'active'), 'tool', case when $5 in ('kubectl', 'az', 'gh', 'git', 'gcx') then $5 else 'other' end, 'refused', $7::text)), $8
		where not exists (select 1 from town.record where kind = $1 and run = $3 and labels->>'call' = $6)`,
		flow.RecordCall, kind, by, connection, path.Base(words[0]), in.ID, map[bool]string{true: "yes", false: "no"}[in.Never != ""], body, p.Work); err != nil {
		fail(w, http.StatusInternalServerError, err.Error())
		return
	}
	s.reply(w, r, http.StatusOK, map[string]string{"id": in.ID})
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
// declares nothing new (doc) changes live only: no new version, no change notice.
func (s *Server) heartbeat(w http.ResponseWriter, r *http.Request) {
	var hb client.Heartbeat
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<16)).Decode(&hb); err != nil || hb.ID == "" || hb.Name == "" {
		fail(w, http.StatusBadRequest, "a heartbeat needs id and name")
		return
	}
	_, err := s.Pool.Exec(r.Context(), `insert into town.defs (kind, name, version, doc, live, by)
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
