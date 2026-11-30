package api

// Your session's side of an investigation: a plan for an investigation that waits for one,
// and the answer you write or override. Ported in part from v1 core/internal/api/plans.go.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"

	"github.com/dbos-inc/dbos-transact-golang/dbos"
	"github.com/jackc/pgx/v5"
	"gopkg.in/yaml.v3"

	"github.com/asitha-w/pw-town/internal/flow"
	"github.com/asitha-w/pw-town/internal/inbox"
	"github.com/asitha-w/pw-town/internal/plan"
	"github.com/asitha-w/pw-town/internal/runes"
)

// investigationPlan is POST /v1/investigations/{id}/plan, body {"text": "<plan>" | "ok" | "stop"}:
// pw plan submit and pw plan ok.
func (s *Server) investigationPlan(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Text string `json:"text"`
	}
	if json.NewDecoder(r.Body).Decode(&in) != nil || strings.TrimSpace(in.Text) == "" {
		fail(w, http.StatusBadRequest, `body: {"text": "<plan as YAML or JSON>" | "ok" | "stop"}`)
		return
	}
	id := r.PathValue("id")
	var rq string
	err := s.Pool.QueryRow(r.Context(), `select id from town.inbox where kind = 'plan' and subject = $1 and state = 'open'`, "inv:"+id).Scan(&rq)
	if err != nil {
		fail(w, http.StatusConflict, fmt.Sprintf("investigation %s is not waiting for a plan (it is %s)", id, s.phase(r.Context(), id)))
		return
	}
	row, code, err := s.planReply(r.Context(), id, rq, in.Text)
	if err != nil {
		fail(w, code, err.Error())
		return
	}
	s.reply(w, r, http.StatusOK, row)
}

// phase says where an investigation is, for a refusal: its outcome, else its Case's state.
func (s *Server) phase(ctx context.Context, id string) string {
	var p string
	if s.Pool.QueryRow(ctx, `select coalesce(i.outcome, t.state) from town.investigations i join town.cases t on t.id = i.case_id
		where i.id = $1`, id).Scan(&p) != nil {
		return "not found"
	}
	return p
}

// planReply checks a reply to an open plan row and, in one transaction, stores the plan version and
// closes the row, which sends it to the investigation (nothing is written unless the send
// commits with it). With no plan yet the text is a whole plan; after a judge `more` it is "ok",
// "stop", or the steps to run instead (a plan's steps: list, or a whole plan whose steps are used).
func (s *Server) planReply(ctx context.Context, inv, rq, text string) (inbox.Row, int, error) {
	var version int
	var latest []byte
	if err := s.Pool.QueryRow(ctx, `select coalesce(max(version), 0), (select body from town.plans where investigation = $1
		order by version desc limit 1) from town.plans where investigation = $1`, inv).Scan(&version, &latest); err != nil {
		return inbox.Row{}, http.StatusInternalServerError, err
	}
	text = strings.TrimSpace(text)
	var doc *plan.Doc
	reply := text
	switch {
	case text == "stop":
	case text == "ok" && version == 0:
		return inbox.Row{}, http.StatusBadRequest, errors.New("no plan is proposed: submit one (pw plan submit <inv> <file>)")
	case text == "ok":
	case version == 0:
		flow.LoadPlaybooks(ctx, s.Pool, s.Town) // a plan may name a playbook written a moment ago
		d, err := plan.Parse([]byte(text), s.Town)
		if err != nil {
			return inbox.Row{}, http.StatusBadRequest, err
		}
		doc = d
	default:
		var steps plan.Doc
		if err := yaml.Unmarshal([]byte(text), &steps); err != nil || len(steps.Steps) == 0 {
			return inbox.Row{}, http.StatusBadRequest, errors.New("give the steps to run (steps: [...]), ok or stop")
		}
		doc = &plan.Doc{}
		if err := json.Unmarshal(latest, doc); err != nil {
			return inbox.Row{}, http.StatusInternalServerError, err
		}
		if err := doc.Add(steps.Steps, s.Town); err != nil {
			return inbox.Row{}, http.StatusBadRequest, err
		}
		b, _ := json.Marshal(map[string]any{"steps": doc.Steps[len(doc.Steps)-len(steps.Steps):]})
		reply = string(b)
	}
	tx, err := s.Pool.Begin(ctx)
	if err != nil {
		return inbox.Row{}, http.StatusInternalServerError, err
	}
	defer tx.Rollback(ctx)
	if doc != nil {
		body, _ := json.Marshal(doc)
		if version == 0 {
			reply = string(body)
		}
		if _, err := tx.Exec(ctx, `insert into town.plans (investigation, version, body, written_by) values ($1, $2, $3, 'session')`,
			inv, version+1, body); err != nil {
			return inbox.Row{}, http.StatusInternalServerError, err
		}
	}
	row, err := inbox.Close(ctx, s.dbosCtx(), tx, rq, reply, "session")
	if errors.Is(err, inbox.ErrNotOpen) {
		return row, http.StatusConflict, fmt.Errorf("%s is not open: the plan was already given", rq)
	}
	if err != nil {
		return row, http.StatusInternalServerError, err
	}
	if s.Core.Hook != nil {
		s.Core.Hook("plan-before-commit")
	}
	if err := tx.Commit(ctx); err != nil {
		return row, http.StatusInternalServerError, err
	}
	return row, http.StatusOK, nil
}

// investigationAnswer is POST /v1/investigations/{id}/answer, body {"text", "decide"}: pw answer.
// You write the answer, or replace the Mayor's. A running investigation ends with it: its steps'
// tokens close, its open rows are withdrawn and, after commit, its workflows are cancelled.
func (s *Server) investigationAnswer(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Text   string `json:"text"`
		Decide bool   `json:"decide"`
	}
	if json.NewDecoder(r.Body).Decode(&in) != nil || strings.TrimSpace(in.Text) == "" {
		fail(w, http.StatusBadRequest, `body: {"text": "...", "decide": false}`)
		return
	}
	ctx, id := r.Context(), r.PathValue("id")
	var caseID string
	var running bool
	err := s.Pool.QueryRow(ctx, `select i.case_id, i.outcome is null from town.investigations i join town.cases t on t.id = i.case_id
		where i.id = $1 and t.state <> 'closed'`, id).Scan(&caseID, &running)
	if err != nil {
		fail(w, http.StatusConflict, fmt.Sprintf("investigation %s is not on an open case (it is %s)", id, s.phase(ctx, id)))
		return
	}
	var cancel []string
	err = pgx.BeginFunc(ctx, s.Pool, func(tx pgx.Tx) error {
		if running {
			var err error
			if cancel, err = endWork(ctx, tx, id, "answered by the overseer"); err != nil {
				return err
			}
		}
		if _, err := tx.Exec(ctx, `update town.investigations set outcome = 'answered', answer = $2, answered_by = 'session',
			stop_reason = null, closed_at = coalesce(closed_at, now()) where id = $1`, id, runes.Cut(in.Text, 4000, "")); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `update town.cases set state = 'answered', answer = $2, answered_by = 'session',
			details = jsonb_set(details, '{decide}', to_jsonb($3::bool)) where id = $1`, caseID, runes.Cut(in.Text, 4000, ""), in.Decide)
		if err != nil {
			return err
		}
		var rq string // the Mayor's answer row, if it has one: you have read it
		if tx.QueryRow(ctx, `select id from town.inbox where wait_key = $1 and state = 'open'`, id+":answer").Scan(&rq) == nil {
			_, err = inbox.Close(ctx, nil, tx, rq, "replaced by the overseer's answer", "session")
		}
		return err
	})
	if err != nil {
		fail(w, http.StatusInternalServerError, err.Error())
		return
	}
	s.cancelWorkflows(ctx, cancel)
	// After commit: the answer stands either way, and the write is keyed, so pw answer again repairs it.
	if err := s.Core.AnswerToKnowledge(ctx, id, runes.Cut(in.Text, 4000, ""), "session", in.Decide); err != nil {
		fail(w, http.StatusInternalServerError, "answered, but writing it to knowledge failed (run pw answer again): "+err.Error())
		return
	}
	s.reply(w, r, http.StatusOK, map[string]any{"investigation": id, "case": caseID, "state": "answered", "decide": in.Decide})
}

// endWork, in tx, fails an investigation's running and parked tasks (their tokens stop working)
// and withdraws the rows it waits on; it returns the workflow to cancel after commit: the
// investigation's, whose steps DBOS cancels with it.
func endWork(ctx context.Context, tx pgx.Tx, inv, why string) ([]string, error) {
	if _, err := tx.Exec(ctx, `update town.tasks set state = 'failed', fail_reason = 'cancelled', ended_at = now()
		where investigation = $1 and state in ('running', 'parked')`, inv); err != nil {
		return nil, err
	}
	if err := inbox.WithdrawSubject(ctx, inbox.Pgx(tx), "inv:"+inv, why); err != nil {
		return nil, err
	}
	return []string{inv}, nil
}

// cancelWorkflows cancels workflows, each with its children, after their rows say they ended; a
// failure is logged (the workflow then runs on, and its writes find the investigation already
// ended). DBOS does not stop a step already running: the runner's progress poll sees its task
// failed and kills its Claude run.
func (s *Server) cancelWorkflows(ctx context.Context, ids []string) {
	d := s.dbosCtx()
	if d == nil || len(ids) == 0 {
		return
	}
	if err := dbos.CancelWorkflows(d, ids, dbos.WithCancelChildren()); err != nil && s.Log != nil {
		s.Log.Warn("cancel workflows", "ids", ids, "err", err)
	}
}
