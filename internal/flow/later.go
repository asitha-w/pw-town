package flow

// The later look: when the Mayor's verdict is later, the investigation ends and a delayed intake
// starts a new one on the same Thread.

import (
	"cmp"
	"slices"

	"github.com/dbos-inc/dbos-transact-golang/dbos"

	"github.com/asitha-w/pw-town/internal/plan"
)

// later ends the investigation with a later look: intake, started as a child and delayed by the
// turn's after, starts a new investigation on the same Thread. That one may use only the connections
// this one's steps used, and counts against the rounds and spend of the chain it continues. The
// end comes first, so the look never finds its Thread still held by this one. The delayed child is
// DBOS's: it survives a restart and fires once (its id is this one's).
func (r *inv) later(t *plan.Turn) (InvestigationOut, error) {
	after, _ := plan.LaterAfter(t.After) // checked with the turn (plan.CheckTurn)
	uses := []string{}                   // not nil: a look whose steps used no connection may use none
	for _, s := range r.doc.Steps {
		for _, u := range s.Uses {
			if !slices.Contains(uses, u) {
				uses = append(uses, u)
			}
		}
	}
	slices.Sort(uses)
	sig := Signal{Kind: SigLater, Thread: r.threadID, By: "mayor", Follows: cmp.Or(r.follows, r.id), Uses: uses, After: r.id}
	out, err := r.end("unanswered", "later", nil)
	if err != nil {
		return out, err
	}
	if err := r.unit(Unit{Name: UnitLater}, func(rec *Rec) error {
		rec.Measures["after_s"], rec.Measures["connections"] = after.Seconds(), float64(len(uses))
		_, err := dbos.RunWorkflow(r.ctx, r.c.intake, sig, dbos.WithWorkflowID(r.id+".later"), dbos.WithQueue(r.c.F.Queues[QueueCore]),
			dbos.WithDelay(after), dbos.WithWorkflowAttributes(attrs(WfIntake, r.threadID, map[string]any{"signal": SigLater})))
		return err
	}); err != nil {
		return InvestigationOut{}, err
	}
	if r.c.Hook != nil {
		r.c.Hook("later")
	}
	return out, nil
}
