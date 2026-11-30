package flow

// Parked steps: a worker that asks a question ends its run; the
// judge answers it (a reply in a more verdict) or asks you for it (ask with for), and the step
// resumes as a continuation: a fresh worker on any runner whose prompt carries the notes, the
// question, the reply and the messages you sent it meanwhile.

import (
	"context"
	"fmt"
	"slices"
	"time"

	"github.com/dbos-inc/dbos-transact-golang/dbos"

	"github.com/asitha-w/pw-town/internal/inbox"
	"github.com/asitha-w/pw-town/internal/plan"
	"github.com/asitha-w/pw-town/internal/runes"
)

// answerParked resumes the parked steps the judge replied to, and waits on you for the one its
// ask is for. It reports whether the ask went to you on a worker's behalf.
func (r *inv) answerParked(t *plan.Turn) (bool, error) {
	ids := make([]string, 0, len(r.parks))
	for id := range r.parks {
		ids = append(ids, id)
	}
	slices.Sort(ids)
	askedFor := false
	for _, id := range ids {
		p := r.parks[id]
		switch {
		case t.Verdict == "more" && t.Replies[id] != "":
			if err := r.resume(id, "mayor", t.Replies[id]); err != nil {
				return false, err
			}
		case t.Verdict == "ask" && t.For == id:
			askedFor = true
			c := r.set
			body := "The worker's question: " + p.Question + "\n\nIts notes: " + p.Notes
			if t.Question != "" {
				body += "\n\nThe Mayor adds: " + t.Question
			}
			key := p.Work + ":q"
			reply, timedOut, err := WaitForPerson[string](r.ctx, r.c, inbox.Item{WaitKey: key, Case: r.caseID, Kind: "question",
				Addressee: "session", Subject: "work:" + p.Work, Body: runes.Cut(body, 4000, ""), Author: "work:" + p.Work, Options: p.Options,
				Command: `pw reply {id} "<text>"`, Message: MsgReply + key, OnTimeout: c.OnQuestionTimeout}, c.QuestionTimeout)
			if err != nil {
				return false, err
			}
			from := "session"
			if timedOut {
				if c.OnQuestionTimeout == "fail" {
					if err := r.failParked(id, "no-reply"); err != nil {
						return false, err
					}
					continue
				}
				from, reply = "timeout", fmt.Sprintf("No reply within %s. Proceed on your best assumption, state the assumption in your finding and lower your confidence.", c.QuestionTimeout)
			}
			if err := r.resume(id, from, reply); err != nil {
				return false, err
			}
		}
	}
	if t.Verdict == "ask" && t.For != "" && !askedFor {
		r.note = "no parked step " + t.For + ": ask for a parked step, or ask your own question"
	}
	return askedFor, nil
}

// resume makes a parked step ready again with its continuation: the parked task is done, the
// messages sent to it are taken into the continuation's prompt.
func (r *inv) resume(id, from, reply string) error {
	p := r.parks[id]
	type took struct {
		At    time.Time
		Tells []string
	}
	tk, err := dbos.RunAsTransaction(r.ctx, r.c.F.DS, func(ctx context.Context, tx dbos.Tx) (took, error) {
		out := took{At: time.Now().UTC()}
		if _, err := tx.Exec(ctx, `update town.tasks set state = 'done', ended_at = coalesce(ended_at, now()) where id = $1 and state = 'parked'`, p.Work); err != nil {
			return out, err
		}
		tells, err := inbox.TakeTells(ctx, tx, "task:"+p.Work)
		for _, t := range tells {
			out.Tells = append(out.Tells, t.Text)
		}
		return out, err
	}, dbos.WithStepName("resume:"+p.Work))
	if err != nil {
		return err
	}
	r.ks[id]++
	r.cont[id] = resumed{K: r.ks[id], Prompt: plan.ContinuationPrompt(r.prompts[id], p.Park, from, tk.At, reply, tk.Tells)}
	delete(r.parks, id)
	delete(r.status, id)
	return nil
}

// failParked fails a parked step (no reply, and hitl.on_question_timeout is fail); the plan's
// retry rule applies: a fresh attempt, without the question.
func (r *inv) failParked(id, why string) error {
	p := r.parks[id]
	delete(r.parks, id)
	if err := r.record(p.Work, StepOut{Outcome: "failed", Reason: why}, 0); err != nil {
		return err
	}
	if r.attempt[id] < 2 {
		delete(r.status, id)
		return nil
	}
	r.status[id], r.fails[id] = plan.Failed, why
	return nil
}

// abandonParked fails, in an ending transaction, the parked tasks nobody will resume, and expires
// the messages sent to them.
func abandonParked(ctx context.Context, tx dbos.Tx, inv string) error {
	rows, err := tx.Query(ctx, `update town.tasks set state = 'failed', fail_reason = 'abandoned', ended_at = now()
		where investigation = $1 and state = 'parked' returning id`, inv)
	if err != nil {
		return err
	}
	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			rows.Close()
			return err
		}
		ids = append(ids, id)
	}
	rows.Close()
	for _, id := range ids {
		if err := inbox.ExpireTells(ctx, tx, "task:"+id); err != nil {
			return err
		}
	}
	return nil
}
