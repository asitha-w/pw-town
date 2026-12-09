package flow

// A proposal: a watch (after a good trial) or a job waits for the overseer's approval. It is a
// short workflow that waits through WaitForPerson and applies the answer with Core.Decide, which
// the API sets (the definition's state, its schedule). Its id names the version, so one version
// has one proposal; pw watch approve and pw job approve answer it as a reply would.

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/dbos-inc/dbos-transact-golang/dbos"
)

// ProposalIn is a version waiting for approval and what the overseer reads before approving.
type ProposalIn struct {
	Kind     string `json:"kind"`
	Name     string `json:"name"`
	Version  int    `json:"version"`
	Question string `json:"question"`
}

// ProposalTimeout is how long a proposal waits; after it the version stays proposed, unanswered.
var ProposalTimeout = 30 * 24 * time.Hour

// ProposalID is the workflow id of a version's proposal.
func ProposalID(kind, name string, version int) string {
	return fmt.Sprintf("proposal:%s/%s@%d", kind, name, version)
}

// Propose starts a version's proposal (from a step inside a workflow, or from the API).
func (c *Core) Propose(in ProposalIn) error {
	_, err := dbos.RunWorkflow(c.F.Ctx, c.proposal, in, dbos.WithWorkflowID(ProposalID(in.Kind, in.Name, in.Version)),
		dbos.WithQueue(c.F.Queues[QueueCore]), dbos.WithWorkflowAttributes(attrs(WfProposal, "", map[string]any{in.Kind: in.Name})))
	return err
}

// Withdraw ends the proposals of a definition's versions other than keep (a newer version was
// proposed, or one was rejected or approved by its own command): their waits leave the cache and
// their workflows are cancelled.
func (c *Core) Withdraw(kind, name string, keep int) error {
	prefix := fmt.Sprintf("proposal:%s/%s@", kind, name)
	ws, err := dbos.ListWorkflows(c.F.Ctx, dbos.WithFilterName(WfProposal), dbos.WithFilterStatus(dbos.WorkflowStatusPending, dbos.WorkflowStatusEnqueued),
		dbos.WithFilterLoadInput(false), dbos.WithFilterLoadOutput(false))
	for _, w := range ws {
		if strings.HasPrefix(w.ID, prefix) && w.ID != ProposalID(kind, name, keep) && err == nil {
			c.Waits.drop(w.ID)
			err = dbos.CancelWorkflow(c.F.Ctx, w.ID)
		}
	}
	return err
}

// Answer answers a version's open proposal with approve or reject, when it has one waiting.
func (c *Core) Answer(kind, name string, version int, answer string) {
	for _, w := range c.Waits.Of(ProposalID(kind, name, version)) {
		c.Reply(w.Item, answer)
	}
}

func (c *Core) proposal(ctx dbos.Context, in ProposalIn) (string, error) {
	r, timedOut, err := WaitForPerson(ctx, c, Ask{Question: in.Question, Options: []string{"approve", "reject"}, Timeout: ProposalTimeout})
	if err != nil || timedOut {
		return "unanswered", err
	}
	_, err = dbos.RunAsStep(ctx, func(sctx context.Context) (bool, error) {
		return true, c.Decide(sctx, in.Kind, in.Name, in.Version, r.Text == "approve")
	}, dbos.WithStepName("decide"))
	return r.Text, err
}
