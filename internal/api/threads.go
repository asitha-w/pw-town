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

// Thread is a row of town.threads as the routes return it. State is where its finding is, live or
// gone, which nobody sets by hand; Seen is the overseer's mark that they have read it.
type Thread struct {
	ID            string          `json:"id"`
	Key           string          `json:"key"`
	Title         string          `json:"title"`
	Source        string          `json:"source"`
	State         string          `json:"state"` // live | gone
	Seen          bool            `json:"seen"`
	Work          string          `json:"work"` // idle | investigating | waiting
	Standing      bool            `json:"standing"`
	Summary       *string         `json:"summary,omitempty"`
	Details       json.RawMessage `json:"details"`
	Findings      int             `json:"findings"`
	FirstSeen     time.Time       `json:"first_seen_at"`
	LastSeen      time.Time       `json:"last_seen_at"`
	GoneAt        *time.Time      `json:"gone_at,omitempty"` // the watch stopped printing the key
	SeenAt        *time.Time      `json:"seen_at,omitempty"`
	Investigation *string         `json:"investigation,omitempty"`
	Note          string          `json:"note,omitempty"` // pw thread open --ask: why the ask started nothing
	Answer        *string         `json:"answer,omitempty"`
	Theme         string          `json:"theme,omitempty"`
	ThemeBy       string          `json:"theme_by,omitempty"` // town | model | overseer
}

const threadCols = `id, key, title, source, work, standing, summary, details, findings, first_seen_at, last_seen_at,
	gone_at, seen_at, investigation, answer, coalesce(theme, ''), coalesce(theme_by, '')`

func scanThread(r pgx.Row) (Thread, error) {
	var t Thread
	err := r.Scan(&t.ID, &t.Key, &t.Title, &t.Source, &t.Work, &t.Standing, &t.Summary, &t.Details, &t.Findings,
		&t.FirstSeen, &t.LastSeen, &t.GoneAt, &t.SeenAt, &t.Investigation, &t.Answer, &t.Theme, &t.ThemeBy)
	t.State, t.Seen = "live", t.SeenAt != nil || t.Standing // a standing Thread is never to be read as a whole
	if t.GoneAt != nil {
		t.State = "gone"
	}
	return t, err
}

// threadList is the Threads, newest first: ?state=live or gone, ?seen=true or false. With neither,
// the ones that still matter: live, or not yet seen. A standing Thread counts as seen: its items
// are settled one by one in the inbox.
func (s *Server) threadList(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	states, seen := []string{"live", "gone"}, q.Get("seen")
	if v := q.Get("state"); v != "" {
		states = strings.Split(v, ",")
	}
	if seen != "" && seen != "true" && seen != "false" {
		fail(w, http.StatusBadRequest, "seen: true or false")
		return
	}
	matter := q.Get("state") == "" && seen == ""
	rows, err := s.Pool.Query(r.Context(), `select `+threadCols+` from town.threads
		where (case when gone_at is null then 'live' else 'gone' end) = any($1)
		and ($2 = '' or (seen_at is not null or standing) = ($2 = 'true'))
		and (not $3 or gone_at is null or (seen_at is null and not standing))
		order by standing desc, last_seen_at desc limit 200`, states, seen, matter)
	if err != nil {
		fail(w, http.StatusInternalServerError, err.Error())
		return
	}
	out, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (Thread, error) { return scanThread(r) })
	if err != nil {
		fail(w, http.StatusInternalServerError, err.Error())
		return
	}
	s.reply(w, r, http.StatusOK, out)
}

func (s *Server) getThread(ctx context.Context, id string) (Thread, error) {
	return scanThread(s.Pool.QueryRow(ctx, `select `+threadCols+` from town.threads where id = $1`, id))
}

// threadByName is a Thread's id from what a command names it by: its id, or its id without th-
// (masshaul-2083 for th-masshaul-2083).
func (s *Server) threadByName(ctx context.Context, name string) string {
	if strings.HasPrefix(name, "th-") {
		return name
	}
	var id string
	if s.Pool.QueryRow(ctx, `select id from town.threads where id = $1`, "th-"+name).Scan(&id) == nil {
		return id
	}
	return name
}

// taskThread: a task token reads only the Thread its investigation belongs to.
func (s *Server) taskMayRead(ctx context.Context, r *http.Request, threadID string) bool {
	p := Who(r)
	if p.Role != Task {
		return true
	}
	var n int
	s.Pool.QueryRow(ctx, `select count(*) from town.tasks t join town.investigations i on i.id = t.investigation
		where t.id = $1 and i.thread_id = $2`, p.Task, threadID).Scan(&n)
	return n > 0
}

func (s *Server) threadGet(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	t, err := s.getThread(r.Context(), id)
	if err != nil || !s.taskMayRead(r.Context(), r, id) {
		fail(w, http.StatusNotFound, "no thread "+id)
		return
	}
	s.reply(w, r, http.StatusOK, t)
}

// logEntry is one line of a Thread's log: what was said, what waited on a person, investigations.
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

func (s *Server) threadLog(w http.ResponseWriter, r *http.Request) {
	ctx, id := r.Context(), r.PathValue("id")
	t, err := s.getThread(ctx, id)
	if err != nil {
		fail(w, http.StatusNotFound, "no thread "+id)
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
	rows, _ := inbox.List(ctx, inbox.Pgx(s.Pool), inbox.Filter{All: true, Thread: id})
	for _, x := range rows {
		out = append(out, logEntry{At: x.CreatedAt, Kind: "inbox", Ref: x.ID, Author: x.Author, Text: x.Title + " (" + x.State + ")"})
	}
	irows, err := s.Pool.Query(ctx, `select id, created_at, started_by, goal from town.investigations where thread_id = $1`, id)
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

// threadOpen opens a Thread from your session, or returns the one with the same key (one per key). With an
// ask (pw ask) the Thread and the ask's signal to intake commit together, unless an investigation
// already runs; the reply waits for the investigation intake starts.
func (s *Server) threadOpen(w http.ResponseWriter, r *http.Request) {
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
	details := map[string]any{}
	if in.Ask != "" {
		details["said"] = []said{{At: time.Now().UTC(), By: "session", Text: runes.Cut(in.Ask, 4000, "")}}
	}
	db, _ := json.Marshal(details)
	ctx := r.Context()
	var t Thread
	var sent string
	err := pgx.BeginFunc(ctx, s.Pool, func(tx pgx.Tx) error {
		id, err := inbox.ThreadID(ctx, inbox.Pgx(tx), in.Key, in.Title, "")
		if err != nil {
			return err
		}
		if in.Key == "" {
			in.Key = "ask/" + strings.TrimPrefix(id, "th-")
		}
		if _, err := tx.Exec(ctx, `insert into town.threads (id, key, title, source, details, nodes) values ($1,$2,$3,'overseer',$4,
			coalesce($5::text[], '{}')) on conflict (key) do nothing`, id, in.Key, in.Title, db, in.Nodes); err != nil {
			return err
		}
		if t, err = scanThread(tx.QueryRow(ctx, `select `+threadCols+` from town.threads where key = $1`, in.Key)); err != nil {
			return err
		}
		var running bool
		tx.QueryRow(ctx, `select exists (select 1 from town.investigations where thread_id = $1 and outcome is null)`, t.ID).Scan(&running)
		if running && in.Ask != "" {
			t.Note = "An investigation is already running on this Thread, so the ask started nothing. Tell it: pw thread say " + t.ID + ` "<text>"`
		}
		if in.Ask == "" || running {
			return nil
		}
		sent, err = s.Core.Send(tx, flow.Signal{Kind: flow.SigAsk, Thread: t.ID, By: "overseer", Goal: in.Ask})
		return err
	})
	if err == nil && sent != "" {
		var inv string
		switch inv, err = s.Core.Await(sent); {
		case errors.Is(err, flow.ErrQueued): // committed: the investigation starts when the core takes it
			err, t.Note = nil, "The ask is queued; its investigation starts when the core takes it. Follow it: pw thread show "+t.ID
		case err == nil:
			t.Investigation = &inv
		}
	}
	if err != nil {
		fail(w, http.StatusInternalServerError, err.Error())
		return
	}
	s.reply(w, r, http.StatusOK, t)
}

// threadSay adds what you (or the Doctor, on Town Health only) said; the Mayor's next turn reads
// it. Kept in details.said, the last 50.
func (s *Server) threadSay(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Text string `json:"text"`
	}
	id, p := r.PathValue("id"), Who(r)
	if json.NewDecoder(r.Body).Decode(&in) != nil || strings.TrimSpace(in.Text) == "" {
		fail(w, http.StatusBadRequest, "body: {\"text\": \"...\"}")
		return
	}
	entry, _ := json.Marshal([]said{{At: time.Now().UTC(), By: p.Role, Text: runes.Cut(in.Text, 4000, "")}})
	tag, err := s.Pool.Exec(r.Context(), `update town.threads set details = jsonb_set(details, '{said}',
		coalesce((select jsonb_agg(e) from (select e from jsonb_array_elements(details->'said') e
		  offset greatest(jsonb_array_length(coalesce(details->'said','[]')) - 49, 0)) x), '[]') || $2::jsonb)
		where id = $1`, id, entry)
	if err != nil {
		fail(w, http.StatusInternalServerError, err.Error())
		return
	}
	if tag.RowsAffected() == 0 {
		fail(w, http.StatusNotFound, "no thread "+id)
		return
	}
	t, _ := s.getThread(r.Context(), id)
	s.reply(w, r, http.StatusOK, t)
}

// threadReinvestigate hands intake a signal to start a new investigation on a Thread; one may run at a time.
func (s *Server) threadReinvestigate(w http.ResponseWriter, r *http.Request) {
	s.steered(w, r, "reinvestigate", r.PathValue("id"), func(w http.ResponseWriter) string {
		s.reinvestigate(w, r)
		return flow.WfWork
	})
}

// reinvestigate sends the signal and waits for intake: a new investigation, or the failed one
// resumed from its record.
func (s *Server) reinvestigate(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Goal string `json:"goal"`
	}
	json.NewDecoder(r.Body).Decode(&in)
	var id string
	err := pgx.BeginFunc(r.Context(), s.Pool, func(tx pgx.Tx) (err error) {
		id, err = s.Core.Send(tx, flow.Signal{Kind: flow.SigReinvestigate, Thread: r.PathValue("id"), By: "overseer", Goal: in.Goal})
		return err
	})
	if err == nil {
		id, err = s.Core.Await(id)
	}
	switch {
	case errors.Is(err, flow.ErrQueued): // committed: the investigation starts when the core takes it
		s.reply(w, r, http.StatusAccepted, map[string]any{"queued": true})
	case errors.Is(err, flow.ErrRunning), errors.Is(err, flow.ErrNoThread):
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
	rows, err := s.Pool.Query(ctx, `select id, body from town.inbox where message = 'runner' and state = 'open'`)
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

// threadSeen is pw thread seen (or close): the overseer has read the Thread. The mark stays while the
// Thread is live and its finding's state holds; the town takes it away when there is something new
// to read. The Thread's open inbox rows that nothing waits on are read with it (an answer's row
// accepted, a watch's seen); a question or plan an investigation waits on stays open, and a running
// investigation goes on: seeing a Thread is not stopping its work (pw answer does that).
func (s *Server) threadSeen(w http.ResponseWriter, r *http.Request) {
	ctx, id := r.Context(), r.PathValue("id")
	t, err := s.getThread(ctx, id)
	switch {
	case err != nil:
		fail(w, http.StatusNotFound, "no thread "+id)
		return
	case t.Standing:
		fail(w, http.StatusConflict, t.Title+" is never seen as a whole: answer its items in the inbox")
		return
	}
	err = pgx.BeginFunc(ctx, s.Pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `update town.threads set seen_at = coalesce(seen_at, now()), seen_by = coalesce(seen_by, 'session')
			where id = $1`, id); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `update town.inbox set state = 'replied',
			reply = case when subject like 'inv:%' then 'accepted' else 'seen' end,
			replied_by = 'session', replied_at = now()
			where thread_id = $1 and state = 'open' and wf_id is null and addressee in ('session', 'overseer')`, id)
		return err
	})
	if err != nil {
		fail(w, http.StatusInternalServerError, err.Error())
		return
	}
	t, _ = s.getThread(ctx, id)
	s.reply(w, r, http.StatusOK, t)
}

func (s *Server) dbosCtx() dbos.Context {
	if s.Core == nil || s.Core.F == nil {
		return nil
	}
	return s.Core.F.Ctx
}
