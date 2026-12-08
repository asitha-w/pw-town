package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/asitha-w/pw-town/internal/inbox"
)

// Routes of the inbox. Every write goes through package inbox.

func addressees(r *http.Request) []string {
	if a := r.URL.Query().Get("addressee"); a != "" {
		return strings.Split(a, ",")
	}
	return []string{"session", "overseer"}
}

func (s *Server) inboxList(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	f := inbox.Filter{Addressees: addressees(r), All: q.Get("all") == "1", Thread: q.Get("thread")}
	if t, err := time.Parse(time.RFC3339Nano, q.Get("since")); err == nil {
		f.Since = t
	}
	wait, _ := strconv.Atoi(q.Get("wait"))
	if wait > 25 {
		wait = 25
	}
	// the database's clock, not the caller's: rows are stamped by it (the host and the container
	// clocks differ). X-Pw-Now is the cursor for the caller's next wait.
	var now time.Time
	if err := s.Pool.QueryRow(r.Context(), "select now()").Scan(&now); err != nil {
		fail(w, http.StatusServiceUnavailable, err.Error())
		return
	}
	w.Header().Set("X-Pw-Now", now.UTC().Format(time.RFC3339Nano))
	if wait > 0 && f.Since.IsZero() {
		f.Since = now
	}
	rows, err := inbox.List(r.Context(), inbox.Pgx(s.Pool), f)
	if err == nil && len(rows) == 0 && wait > 0 {
		rows, err = s.waitInbox(r.Context(), f, time.Duration(wait)*time.Second)
	}
	if err != nil {
		fail(w, http.StatusInternalServerError, err.Error())
		return
	}
	s.reply(w, r, http.StatusOK, rows)
}

// waitInbox long-polls: LISTEN town_changed and re-list on each 'inbox' notification.
func (s *Server) waitInbox(ctx context.Context, f inbox.Filter, d time.Duration) ([]inbox.Row, error) {
	ctx, cancel := context.WithTimeout(ctx, d)
	defer cancel()
	conn, err := s.Pool.Acquire(ctx)
	if err != nil {
		return nil, err
	}
	defer conn.Release()
	if _, err := conn.Exec(ctx, "listen town_changed"); err != nil {
		return nil, err
	}
	defer conn.Exec(context.Background(), "unlisten town_changed")
	for {
		rows, err := inbox.List(ctx, inbox.Pgx(s.Pool), f) // after LISTEN, so no row is missed
		if err != nil || len(rows) > 0 {
			return rows, err
		}
		for {
			n, err := conn.Conn().WaitForNotification(ctx)
			if err != nil {
				return []inbox.Row{}, nil // the wait ran out
			}
			if n.Payload == "inbox" {
				break
			}
		}
	}
}

func (s *Server) inboxGet(w http.ResponseWriter, r *http.Request) {
	row, err := inbox.Get(r.Context(), inbox.Pgx(s.Pool), r.PathValue("id"))
	if err != nil {
		fail(w, http.StatusNotFound, "no inbox item "+r.PathValue("id"))
		return
	}
	s.reply(w, r, http.StatusOK, row)
}

// closeRow closes an inbox row in a transaction that also sends the reply to the waiting workflow.
func (s *Server) closeRow(ctx context.Context, id, reply, by string, allowed func(inbox.Row) error) (inbox.Row, int, error) {
	row, err := inbox.Get(ctx, inbox.Pgx(s.Pool), id)
	if err != nil {
		return row, http.StatusNotFound, fmt.Errorf("no inbox item %s", id)
	}
	if err := allowed(row); err != nil {
		return row, http.StatusForbidden, err
	}
	tx, err := s.Pool.Begin(ctx)
	if err != nil {
		return row, http.StatusInternalServerError, err
	}
	defer tx.Rollback(ctx)
	var d = s.dbosCtx()
	row, err = inbox.Close(ctx, d, tx, id, reply, by)
	if errors.Is(err, inbox.ErrNotOpen) {
		return row, http.StatusConflict, fmt.Errorf("%s is not open", id)
	}
	if err == nil {
		err = tx.Commit(ctx)
	}
	if err != nil {
		return row, http.StatusInternalServerError, err
	}
	return row, http.StatusOK, nil
}

func (s *Server) inboxReply(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Text string `json:"text"`
	}
	if json.NewDecoder(r.Body).Decode(&in) != nil || strings.TrimSpace(in.Text) == "" {
		fail(w, http.StatusBadRequest, "body: {\"text\": \"...\"}")
		return
	}
	// A plan row is checked like pw plan submit: nothing unchecked reaches the investigation.
	if x, err := inbox.Get(r.Context(), inbox.Pgx(s.Pool), r.PathValue("id")); err == nil && x.What == "plan" {
		row, code, err := s.planReply(r.Context(), strings.TrimPrefix(x.Subject, "inv:"), x.ID, in.Text)
		if err != nil {
			fail(w, code, err.Error())
			return
		}
		s.reply(w, r, code, row)
		return
	}
	row, code, err := s.closeRow(r.Context(), r.PathValue("id"), in.Text, "session", func(x inbox.Row) error {
		switch {
		case x.Waits && x.Kind == inbox.Direction:
			return nil
		case x.Kind == inbox.Approval:
			return fmt.Errorf("approvals are made by the overseer: %s", x.Command)
		}
		return fmt.Errorf("this %s is not replied to: %s", x.Kind, x.Command)
	})
	if err != nil {
		fail(w, code, err.Error())
		return
	}
	s.reply(w, r, code, row)
}

func (s *Server) inboxDone(w http.ResponseWriter, r *http.Request) {
	row, code, err := s.closeRow(r.Context(), r.PathValue("id"), "done", "session", func(x inbox.Row) error {
		if x.Waits || x.Kind == "tell" || !strings.HasPrefix(x.Subject, "inv:") && !strings.HasPrefix(x.Subject, "notice:") {
			return fmt.Errorf("only what an answer or a watch asks is marked done; this %s: %s", x.Kind, x.Command)
		}
		return nil
	})
	if err != nil {
		fail(w, code, err.Error())
		return
	}
	s.reply(w, r, code, row)
}
