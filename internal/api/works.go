package api

// Works and waits: start an ask (POST /v1/work), list the Works (GET /v1/work), list the open
// waits (GET /v1/inbox, from the core's cache) and reply to one (POST /v1/inbox/{id}/reply).

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/asitha-w/pw-town/internal/api/client"
	"github.com/asitha-w/pw-town/internal/flow"
	"github.com/asitha-w/pw-town/internal/runes"
	"github.com/asitha-w/pw-town/internal/watch"
)

const workCols = `id, coalesce(town.id_of('work', id), ''), key, title, theme, source, coalesce(watch, ''), state, progress, nodes, started_at`

func scanWork(row pgx.Row) (client.Work, error) {
	var x client.Work
	err := row.Scan(&x.Ref, &x.ID, &x.Key, &x.Title, &x.Theme, &x.Source, &x.Watch, &x.State, &x.Progress, &x.Nodes, &x.StartedAt)
	return x, err
}

// workRef is a Work's workflow id from its readable id (work-3) or its workflow id.
func (s *Server) workRef(ctx context.Context, id string) (string, bool) {
	var ref string
	err := s.Pool.QueryRow(ctx, `select id from town.work where id = $1 or id = (select ref from town.enums where set = 'id' and value = $1)`, strings.ToLower(id)).Scan(&ref)
	return ref, err == nil
}

// workStart is POST /v1/work (pw ask): {ask, nodes}. A Work under the key ask/<the question> starts;
// the same question while its Work runs is that Work.
func (s *Server) workStart(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Ask     string   `json:"ask"`
		Nodes   []string `json:"nodes"`
		Citizen bool     `json:"citizen"`
	}
	if json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<16)).Decode(&in) != nil || strings.TrimSpace(in.Ask) == "" || len(in.Ask) > 4000 {
		fail(w, http.StatusBadRequest, `body: {"ask": 1-4000 chars, "nodes"?: ["system/..."]}`)
		return
	}
	for _, n := range in.Nodes {
		if !watch.NodeRe.MatchString(n) {
			fail(w, http.StatusBadRequest, n+" is not a node id")
			return
		}
	}
	ask := strings.Join(strings.Fields(in.Ask), " ")
	id, _, err := s.Core.StartWork(r.Context(), flow.WorkIn{Key: "ask/" + runes.Cut(ask, 200, ""), Title: runes.Cut(ask, 120, "…"),
		Source: flow.SourceAsk, Goal: ask, Nodes: in.Nodes, Citizen: in.Citizen})
	if err != nil {
		fail(w, http.StatusInternalServerError, err.Error())
		return
	}
	x, err := scanWork(s.Pool.QueryRow(r.Context(), `select `+workCols+` from town.work where id = $1`, id))
	if err != nil {
		fail(w, http.StatusInternalServerError, err.Error())
		return
	}
	s.reply(w, r, http.StatusOK, x)
}

// workList is GET /v1/work: the running Works, newest first, each with its open waits.
func (s *Server) workList(w http.ResponseWriter, r *http.Request) {
	rows, err := s.Pool.Query(r.Context(), `select `+workCols+` from town.work order by started_at desc`)
	if err != nil {
		fail(w, http.StatusInternalServerError, err.Error())
		return
	}
	out, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (client.Work, error) { return scanWork(row) })
	if err != nil {
		fail(w, http.StatusInternalServerError, err.Error())
		return
	}
	for i := range out {
		out[i].Waits = s.Core.Waits.Of(out[i].Ref)
	}
	s.reply(w, r, http.StatusOK, out)
}

// inboxList is GET /v1/inbox: the open waits, oldest first.
func (s *Server) inboxList(w http.ResponseWriter, r *http.Request) {
	s.reply(w, r, http.StatusOK, s.Core.Waits.List())
}

// inboxReply is POST /v1/inbox/{id}/reply {text}: the reply to one open wait. 409 when the item is
// not open (answered, withdrawn, or never opened).
func (s *Server) inboxReply(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Text string `json:"text"`
	}
	if json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<16)).Decode(&in) != nil || strings.TrimSpace(in.Text) == "" {
		fail(w, http.StatusBadRequest, `body: {"text": "..."}`)
		return
	}
	wt, err := s.Core.Reply(r.PathValue("id"), in.Text)
	switch {
	case errors.Is(err, flow.ErrNoWait):
		fail(w, http.StatusConflict, err.Error())
	case errors.Is(err, flow.ErrNotOption):
		fail(w, http.StatusBadRequest, err.Error())
	case err != nil:
		fail(w, http.StatusInternalServerError, err.Error())
	default:
		s.reply(w, r, http.StatusOK, wt)
	}
}
