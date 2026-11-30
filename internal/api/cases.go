package api

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/dbos-inc/dbos-transact-golang/dbos"
	"github.com/jackc/pgx/v5"

	"github.com/asitha-w/pw-town/internal/api/client"
	"github.com/asitha-w/pw-town/internal/flow"
	"github.com/asitha-w/pw-town/internal/inbox"
	"github.com/asitha-w/pw-town/internal/runes"
)

// Case is a row of town.cases as the routes return it.
type Case struct {
	ID            string          `json:"id"`
	Key           string          `json:"key"`
	Title         string          `json:"title"`
	Source        string          `json:"source"`
	State         string          `json:"state"`
	Standing      bool            `json:"standing"`
	Summary       *string         `json:"summary,omitempty"`
	Details       json.RawMessage `json:"details"`
	Findings      int             `json:"findings"`
	FirstSeen     time.Time       `json:"first_seen_at"`
	LastSeen      time.Time       `json:"last_seen_at"`
	ClearedAt     *time.Time      `json:"cleared_at,omitempty"` // the watch stopped printing the key
	Investigation *string         `json:"investigation,omitempty"`
	Note          string          `json:"note,omitempty"` // pw case open --ask: why the ask started nothing
	Answer        *string         `json:"answer,omitempty"`
	ClosedAt      *time.Time      `json:"closed_at,omitempty"`
}

const caseCols = `id, key, title, source, state, standing, summary, details, findings, first_seen_at, last_seen_at,
	cleared_at, investigation, answer, closed_at`

func scanCase(r pgx.Row) (Case, error) {
	var t Case
	err := r.Scan(&t.ID, &t.Key, &t.Title, &t.Source, &t.State, &t.Standing, &t.Summary, &t.Details, &t.Findings,
		&t.FirstSeen, &t.LastSeen, &t.ClearedAt, &t.Investigation, &t.Answer, &t.ClosedAt)
	return t, err
}

var caseStates = []string{"open", "investigating", "waiting", "answered", "closed"}

func (s *Server) caseList(w http.ResponseWriter, r *http.Request) {
	states := caseStates[:4]
	if q := r.URL.Query().Get("state"); q != "" {
		states = strings.Split(q, ",")
	}
	rows, err := s.Pool.Query(r.Context(), `select `+caseCols+` from town.cases where state = any($1)
		order by standing desc, last_seen_at desc limit 200`, states)
	if err != nil {
		fail(w, http.StatusInternalServerError, err.Error())
		return
	}
	out, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (Case, error) { return scanCase(r) })
	if err != nil {
		fail(w, http.StatusInternalServerError, err.Error())
		return
	}
	s.reply(w, r, http.StatusOK, out)
}

func (s *Server) getCase(ctx context.Context, id string) (Case, error) {
	return scanCase(s.Pool.QueryRow(ctx, `select `+caseCols+` from town.cases where id = $1`, id))
}

// taskCase: a task token reads only the Case its investigation belongs to.
func (s *Server) taskMayRead(ctx context.Context, r *http.Request, caseID string) bool {
	p := Who(r)
	if p.Role != Task {
		return true
	}
	var n int
	s.Pool.QueryRow(ctx, `select count(*) from town.tasks t join town.investigations i on i.id = t.investigation
		where t.id = $1 and i.case_id = $2`, p.Task, caseID).Scan(&n)
	return n > 0
}

func (s *Server) caseGet(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	t, err := s.getCase(r.Context(), id)
	if err != nil || !s.taskMayRead(r.Context(), r, id) {
		fail(w, http.StatusNotFound, "no case "+id)
		return
	}
	s.reply(w, r, http.StatusOK, t)
}

// logEntry is one line of a Case's log: what was said, what waited on a person, investigations.
type logEntry struct {
	At     time.Time `json:"at"`
	Kind   string    `json:"kind"` // said | inbox | investigation
	Ref    string    `json:"ref,omitempty"`
	Author string    `json:"author"`
	Text   string    `json:"text"`
}

type said struct {
	At   time.Time `json:"at"`
	By   string    `json:"by"`
	Text string    `json:"text"`
}

func (s *Server) caseLog(w http.ResponseWriter, r *http.Request) {
	ctx, id := r.Context(), r.PathValue("id")
	t, err := s.getCase(ctx, id)
	if err != nil {
		fail(w, http.StatusNotFound, "no case "+id)
		return
	}
	var d struct {
		Said []said `json:"said"`
	}
	json.Unmarshal(t.Details, &d)
	out := []logEntry{}
	for _, x := range d.Said {
		out = append(out, logEntry{At: x.At, Kind: "said", Author: x.By, Text: x.Text})
	}
	rows, _ := inbox.List(ctx, inbox.Pgx(s.Pool), inbox.Filter{All: true, Case: id})
	for _, x := range rows {
		out = append(out, logEntry{At: x.CreatedAt, Kind: "inbox", Ref: x.ID, Author: x.Author, Text: x.Title + " (" + x.State + ")"})
	}
	irows, err := s.Pool.Query(ctx, `select id, created_at, started_by, goal from town.investigations where case_id = $1`, id)
	if err == nil {
		for irows.Next() {
			var e logEntry
			irows.Scan(&e.Ref, &e.At, &e.Author, &e.Text)
			e.Kind = "investigation"
			out = append(out, e)
		}
		irows.Close()
	}
	slices.SortStableFunc(out, func(a, b logEntry) int { return a.At.Compare(b.At) })
	s.reply(w, r, http.StatusOK, out)
}

// caseOpen opens a Case from your session, or returns the open one with the same key. With an
// ask (pw ask) an investigation of it starts in the same transaction, unless one already runs.
func (s *Server) caseOpen(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Key   string   `json:"key"`
		Title string   `json:"title"`
		Ask   string   `json:"ask"`
		Nodes []string `json:"nodes"`
	}
	if json.NewDecoder(r.Body).Decode(&in) != nil || strings.TrimSpace(in.Title) == "" {
		fail(w, http.StatusBadRequest, "body: {\"key\"?, \"title\", \"ask\"?, \"nodes\"?}")
		return
	}
	in.Title = runes.Cut(in.Title, 120, "")
	id := inbox.NewID("cs-")
	if in.Key == "" {
		in.Key = "ask/" + strings.TrimPrefix(id, "cs-")
	}
	details := map[string]any{}
	if in.Ask != "" {
		details["said"] = []said{{At: time.Now().UTC(), By: "session", Text: runes.Cut(in.Ask, 4000, "")}}
	}
	db, _ := json.Marshal(details)
	ctx := r.Context()
	var t Case
	err := pgx.BeginFunc(ctx, s.Pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `insert into town.cases (id, key, title, source, details, nodes) values ($1,$2,$3,'overseer',$4,
			coalesce($5::text[], '{}')) on conflict (key) where state <> 'closed' do nothing`, id, in.Key, in.Title, db, in.Nodes); err != nil {
			return err
		}
		var err error
		if t, err = scanCase(tx.QueryRow(ctx, `select `+caseCols+` from town.cases where key = $1 and state <> 'closed'`, in.Key)); err != nil {
			return err
		}
		var running bool
		tx.QueryRow(ctx, `select exists (select 1 from town.investigations where case_id = $1 and outcome is null)`, t.ID).Scan(&running)
		if running && in.Ask != "" {
			t.Note = "An investigation is already running on this Case, so the ask started nothing. Tell it: pw case say " + t.ID + ` "<text>"`
		}
		if in.Ask == "" || running {
			return nil
		}
		inv, err := s.Core.StartInvestigation(ctx, tx, t.ID, "overseer", runes.Cut(in.Ask, 4000, ""), nil)
		t.Investigation = &inv
		return err
	})
	if err != nil {
		fail(w, http.StatusInternalServerError, err.Error())
		return
	}
	s.reply(w, r, http.StatusOK, t)
}

// caseSay adds what you (or the Doctor, on Town Health only) said; the Mayor's next turn reads
// it. Kept in details.said, the last 50.
func (s *Server) caseSay(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Text string `json:"text"`
	}
	id, p := r.PathValue("id"), Who(r)
	if json.NewDecoder(r.Body).Decode(&in) != nil || strings.TrimSpace(in.Text) == "" {
		fail(w, http.StatusBadRequest, "body: {\"text\": \"...\"}")
		return
	}
	entry, _ := json.Marshal([]said{{At: time.Now().UTC(), By: p.Role, Text: runes.Cut(in.Text, 4000, "")}})
	tag, err := s.Pool.Exec(r.Context(), `update town.cases set details = jsonb_set(details, '{said}',
		coalesce((select jsonb_agg(e) from (select e from jsonb_array_elements(details->'said') e
		  offset greatest(jsonb_array_length(coalesce(details->'said','[]')) - 49, 0)) x), '[]') || $2::jsonb)
		where id = $1 and state <> 'closed'`, id, entry)
	if err != nil {
		fail(w, http.StatusInternalServerError, err.Error())
		return
	}
	if tag.RowsAffected() == 0 {
		fail(w, http.StatusNotFound, "no open case "+id)
		return
	}
	t, _ := s.getCase(r.Context(), id)
	s.reply(w, r, http.StatusOK, t)
}

// caseReinvestigate starts a new investigation on a Case; one may run at a time.
func (s *Server) caseReinvestigate(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Goal string `json:"goal"`
	}
	json.NewDecoder(r.Body).Decode(&in)
	var id string
	err := pgx.BeginFunc(r.Context(), s.Pool, func(tx pgx.Tx) (err error) {
		id, err = s.Core.StartInvestigation(r.Context(), tx, r.PathValue("id"), "overseer", runes.Cut(in.Goal, 4000, ""), nil)
		return err
	})
	switch {
	case errors.Is(err, flow.ErrRunning), errors.Is(err, flow.ErrNoCase):
		fail(w, http.StatusConflict, err.Error())
	case err != nil:
		fail(w, http.StatusInternalServerError, err.Error())
	default:
		s.reply(w, r, http.StatusOK, map[string]string{"investigation": id})
	}
}

// wakeRunnerWaits closes the open runner rows whose queues the heartbeating runner serves, so the
// waiting investigation checks its runners again (inbox kind runner).
func (s *Server) wakeRunnerWaits(ctx context.Context, hb client.Heartbeat) {
	rows, err := s.Pool.Query(ctx, `select id, body from town.inbox where kind = 'runner' and state = 'open'`)
	if err != nil {
		return
	}
	var ids []string
	for rows.Next() {
		var id, body string
		if rows.Scan(&id, &body) != nil {
			continue
		}
		for _, line := range strings.Split(body, "\n") {
			if need, ok := strings.CutPrefix(line, flow.RunnerNeeds); ok &&
				slices.ContainsFunc(strings.Fields(need), func(q string) bool { return slices.Contains(hb.Serves, q) }) {
				ids = append(ids, id)
			}
		}
	}
	rows.Close()
	for _, id := range ids {
		if _, _, err := s.closeRow(ctx, id, "up", "core", func(inbox.Row) error { return nil }); err != nil {
			s.Log.Warn("wake runner wait", "row", id, "err", err)
		}
	}
}

// caseClose closes a Case: its open answer row is accepted, other open rows are withdrawn, and a
// running investigation is ended (stop reason cancelled) the way pw answer ends it.
func (s *Server) caseClose(w http.ResponseWriter, r *http.Request) {
	ctx, id := r.Context(), r.PathValue("id")
	t, err := s.getCase(ctx, id)
	switch {
	case err != nil:
		fail(w, http.StatusNotFound, "no case "+id)
		return
	case t.Standing:
		fail(w, http.StatusConflict, t.Title+" never closes")
		return
	case t.State == "closed":
		fail(w, http.StatusConflict, id+" is already closed")
		return
	}
	var cancel []string
	err = pgx.BeginFunc(ctx, s.Pool, func(tx pgx.Tx) error {
		var inv string
		if tx.QueryRow(ctx, `update town.investigations set outcome = 'stopped', stop_reason = 'cancelled', closed_at = now()
			where case_id = $1 and outcome is null returning id`, id).Scan(&inv) == nil {
			var err error
			if cancel, err = endWork(ctx, tx, inv, "the case was closed"); err != nil {
				return err
			}
		}
		if _, err := tx.Exec(ctx, `update town.cases set state = 'closed', closed_at = now(), closed_by = 'session' where id = $1`, id); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `update town.inbox set state = case when kind = 'answer' then 'replied' else 'withdrawn' end,
			reply = case when kind = 'answer' then 'accepted' end, replied_by = case when kind = 'answer' then 'session' end,
			replied_at = case when kind = 'answer' then now() end
			where case_id = $1 and state = 'open' and (wf_id is null or wf_id = any($2))`, id, cancel)
		return err
	})
	if err != nil {
		fail(w, http.StatusInternalServerError, err.Error())
		return
	}
	s.cancelWorkflows(ctx, cancel)
	t, _ = s.getCase(ctx, id)
	s.reply(w, r, http.StatusOK, t)
}

func (s *Server) dbosCtx() dbos.Context {
	if s.Core == nil || s.Core.F == nil {
		return nil
	}
	return s.Core.F.Ctx
}
