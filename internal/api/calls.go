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
	if p.Caller == Task {
		by, kind, reason = p.Task, p.Kind, "in the worker's shell"
		var uses []string
		s.Pool.QueryRow(ctx, `select coalesce(array(select jsonb_array_elements_text(scope->'connections')), '{}') from town.tasks where id = $1`, p.Task).Scan(&uses)
		for _, u := range uses {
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
	if _, err := s.Pool.Exec(ctx, `insert into town.record (kind, name, run, labels, body)
		select $1, $2, $3, jsonb_strip_nulls(jsonb_build_object('call', $6::text, 'connection', $4::text, 'agreement',
			(select id from town.connections c where c.name = $4 and c.state = 'active'), 'tool', case when $5 in ('kubectl', 'az', 'gh', 'git', 'gcx') then $5 else 'other' end, 'refused', $7::text)), $8
		where not exists (select 1 from town.record where kind = $1 and run = $3 and labels->>'call' = $6)`,
		flow.RecordCall, kind, by, connection, path.Base(words[0]), in.ID, map[bool]string{true: "yes", false: "no"}[in.Never != ""], body); err != nil {
		fail(w, http.StatusInternalServerError, err.Error())
		return
	}
	s.reply(w, r, http.StatusOK, map[string]string{"id": in.ID})
}

// stopFlag reads the kill switch: on, and whether it stops your session's calls too.
func (s *Server) stopFlag(ctx context.Context) (stopped, all bool) {
	err := s.Pool.QueryRow(ctx, `SELECT coalesce((value->>'all')::boolean, false) FROM town.settings WHERE key = 'stopped'`).Scan(&all)
	return err == nil, all
}

// heartbeat is POST /v1/runners/heartbeat: the core upserts town.runners.
func (s *Server) heartbeat(w http.ResponseWriter, r *http.Request) {
	var hb client.Heartbeat
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<16)).Decode(&hb); err != nil || hb.ID == "" || hb.Name == "" {
		fail(w, http.StatusBadRequest, "a heartbeat needs id and name")
		return
	}
	_, err := s.Pool.Exec(r.Context(), `INSERT INTO town.runners (id, name, place, serves, version, started_at, last_seen_at)
		VALUES ($1,$2,$3,$4,$5,$6,now()) ON CONFLICT (id) DO UPDATE SET name = $2, place = $3, serves = $4,
		version = $5, started_at = $6, last_seen_at = now()`,
		hb.ID, hb.Name, hb.Where, hb.Serves, hb.Version, hb.StartedAt)
	if err != nil {
		fail(w, http.StatusBadRequest, err.Error())
		return
	}
	if s.OnHeartbeat != nil {
		s.OnHeartbeat(r.Context(), hb)
	}
	s.reply(w, r, http.StatusOK, map[string]bool{"ok": true})
}
