package api

import (
	"context"
	"strings"
	"time"

	"github.com/dbos-inc/dbos-transact-golang/dbos"

	"github.com/asitha-w/pw-town/internal/api/client"
	"github.com/asitha-w/pw-town/internal/flow"
	"github.com/asitha-w/pw-town/internal/runes"
)

// Workflows is the Health tab's Workflows and queues section and Last failures, from DBOS's aggregates, queues and
// failed workflows (its client), town.yaml's runners and the inbox rows a workflow waits on a person
// for. DBOS's aggregates scan its workflow history: the page reads them only when Health is shown.
func (s *Server) Workflows(ctx context.Context) (client.Workflows, error) {
	e := client.Workflows{Workflows: []client.WorkflowRow{}, Failures: []client.FailureRow{}}
	if s.Core == nil || s.Core.F == nil {
		return e, nil
	}
	d := s.Core.F.Ctx
	rows := map[string]*client.WorkflowRow{}
	for _, n := range []string{flow.WfSchedule, flow.WfProbe, flow.WfScript, flow.WfWork, flow.WfCitizen, flow.WfAgent, flow.WfProposal, flow.WfUpkeep} {
		e.Workflows = append(e.Workflows, client.WorkflowRow{Name: n})
	}
	for i := range e.Workflows {
		rows[e.Workflows[i].Name] = &e.Workflows[i]
	}
	live, err := dbos.GetWorkflowAggregates(d, dbos.GetWorkflowAggregatesInput{GroupByName: true, GroupByStatus: true, SelectCount: true,
		Status: []dbos.WorkflowStatusType{dbos.WorkflowStatusEnqueued, dbos.WorkflowStatusDelayed, dbos.WorkflowStatusPending}})
	if err != nil {
		return e, err
	}
	ended, err := dbos.GetWorkflowAggregates(d, dbos.GetWorkflowAggregatesInput{GroupByName: true, GroupByStatus: true, SelectCount: true,
		CompletedAfter: time.Now().Add(-24 * time.Hour), Status: []dbos.WorkflowStatusType{dbos.WorkflowStatusSuccess,
			dbos.WorkflowStatusCancelled, dbos.WorkflowStatusError, dbos.WorkflowStatusMaxRecoveryAttemptsExceeded}})
	if err != nil {
		return e, err
	}
	for _, a := range append(live, ended...) {
		n, st := a.Group["name"], a.Group["status"]
		if n == nil || st == nil || a.Count == nil || rows[*n] == nil {
			continue
		}
		r := rows[*n]
		switch dbos.WorkflowStatusType(*st) {
		case dbos.WorkflowStatusPending:
			r.Running += int(*a.Count)
		case dbos.WorkflowStatusEnqueued, dbos.WorkflowStatusDelayed:
			r.Queued += int(*a.Count)
		case dbos.WorkflowStatusSuccess:
			r.Done += int(*a.Count)
		case dbos.WorkflowStatusCancelled:
			r.Cancelled += int(*a.Count)
		default:
			r.Failed += int(*a.Count)
		}
	}
	for _, wt := range s.Core.Waits.List() { // the workflows waiting on a person
		if r := rows[map[bool]string{true: flow.WfProposal, false: flow.WfWork}[strings.HasPrefix(wt.Work, "proposal:")]]; r != nil {
			r.Person++
		}
	}
	if e.Queues, err = queueLoads(d, flow.QueuesOf(s.Town)...); err != nil {
		return e, err
	}
	if s.Town != nil {
		for _, r := range s.Town.Runners {
			e.Runners = append(e.Runners, client.RunnerRow{Name: r.Name, Where: r.Where, Serves: r.Serves})
		}
	}
	ws, err := dbos.ListWorkflows(d, dbos.WithFilterStatus(dbos.WorkflowStatusError, dbos.WorkflowStatusMaxRecoveryAttemptsExceeded),
		dbos.WithFilterSortDesc(), dbos.WithFilterLimit(10), dbos.WithFilterLoadInput(false), dbos.WithFilterLoadOutput(false))
	for _, w := range ws {
		f := client.FailureRow{ID: w.ID, Name: w.Name, At: w.UpdatedAt}
		f.Work, _ = w.Attributes["work"].(string)
		if w.Error != nil {
			f.Error = runes.Cut(w.Error.Error(), 200, "…")
		}
		e.Failures = append(e.Failures, f)
	}
	return e, err
}
