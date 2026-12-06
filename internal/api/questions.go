package api

// A worker's question (pw question: the step parks) and the overseer steering a step.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"

	"github.com/dbos-inc/dbos-transact-golang/dbos"
	"github.com/jackc/pgx/v5"

	"github.com/asitha-w/pw-town/internal/api/client"
	"github.com/asitha-w/pw-town/internal/flow"
	"github.com/asitha-w/pw-town/internal/inbox"
)

// Parked is what pw question prints: the worker must stop.
const Parked = "Recorded. Stop now. Do not call pw result. This step will be restarted with the reply."

var errTooMany = errors.New("too many questions")

// question is POST /v1/tasks/self/question (a step's token), body {text, notes, options}. In one
// transaction the task is parked (its token stops working), the question and notes are kept on it,
// and the outcome parked is sent to the agent workflow. No inbox row: the judge reads the question
// first, and answers it or asks you.
func (s *Server) question(w http.ResponseWriter, r *http.Request) {
	p, ctx := Who(r), r.Context()
	var in struct {
		Text    string   `json:"text"`
		Notes   string   `json:"notes"`
		Options []string `json:"options"`
	}
	if json.NewDecoder(r.Body).Decode(&in) != nil || strings.TrimSpace(in.Text) == "" || len(in.Text) > 1000 ||
		strings.TrimSpace(in.Notes) == "" || len(in.Notes) > 4000 || len(in.Options) > 8 {
		fail(w, http.StatusBadRequest, `body: {"text": 1-1000 chars, "notes": 1-4000 chars (what you have established), "options": at most 8}`)
		return
	}
	if p.Kind != "step" {
		fail(w, http.StatusForbidden, "only a worker asks with pw question")
		return
	}
	max := s.Town.HITL.MaxQuestionsPerStep
	err := pgx.BeginFunc(ctx, s.Pool, func(tx pgx.Tx) error {
		var asked int
		var profile string
		// every park of this attempt of the step counts, across its continuations
		if err := tx.QueryRow(ctx, `select coalesce(t.profile, ''), (select coalesce(sum(questions), 0) from town.tasks o
			where o.investigation = t.investigation and o.step = t.step and o.attempt = t.attempt)
			from town.tasks t where t.id = $1 for update`, p.Task).Scan(&profile, &asked); err != nil {
			return err
		}
		if profile == "mayor" {
			return fmt.Errorf("%w: the Mayor asks with pw result --verdict ask", errTaskEnded)
		}
		if asked >= max {
			return errTooMany
		}
		park, _ := json.Marshal(map[string]any{"parked": in})
		tag, err := tx.Exec(ctx, `update town.tasks set state = 'parked', questions = questions + 1, result = $2
			where id = $1 and state = 'running'`, p.Task, park)
		if err != nil {
			return err
		}
		if tag.RowsAffected() == 0 {
			return errTaskEnded
		}
		return dbos.Send(s.dbosCtx(), p.Task, flow.StepOut{Outcome: "parked", Question: in.Text, Notes: in.Notes, Options: in.Options},
			flow.MsgOutcome, dbos.WithSendTransaction(tx), dbos.WithIdempotencyKey(p.Task+":parked"))
	})
	switch {
	case errors.Is(err, errTooMany):
		fail(w, http.StatusTooManyRequests, fmt.Sprintf("this step has asked %d questions: answer with what you have (pw result)", max))
	case errors.Is(err, errTaskEnded):
		fail(w, http.StatusConflict, err.Error())
	case err != nil:
		fail(w, http.StatusInternalServerError, err.Error())
	default:
		s.reply(w, r, http.StatusOK, map[string]string{"task": p.Task, "state": "parked", "say": Parked})
	}
}

// messages are a running step's open tells, marked delivered as they go out: each once.
func (s *Server) messages(ctx context.Context, p client.Principal) []client.Message {
	if p.Kind != "step" {
		return nil
	}
	var running bool
	if s.Pool.QueryRow(ctx, `select state = 'running' from town.tasks where id = $1`, p.Task).Scan(&running); !running {
		return nil // a parked step gets them in its continuation's prompt
	}
	tells, err := inbox.TakeTells(ctx, inbox.Pgx(s.Pool), "task:"+p.Task)
	if err != nil {
		return nil
	}
	out := make([]client.Message, 0, len(tells))
	for _, t := range tells {
		out = append(out, client.Message{At: t.At, Text: t.Text})
	}
	return out
}
