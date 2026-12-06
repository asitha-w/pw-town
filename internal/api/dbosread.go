package api

import (
	"sort"
	"time"

	"github.com/dbos-inc/dbos-transact-golang/dbos"

	"github.com/asitha-w/pw-town/internal/api/client"
	"github.com/asitha-w/pw-town/internal/flow"
)

// The town reads DBOS's state through DBOS's client, never by SQL on its tables, so a DBOS upgrade
// that changes its schema changes nothing here.

// queueLoads is the work on each DBOS queue, oldest waiting first in time, from DBOS's aggregates,
// with every known queue listed, idle or not.
func queueLoads(d dbos.Context, known ...string) ([]client.QueueRow, error) {
	rows, err := dbos.GetWorkflowAggregates(d, dbos.GetWorkflowAggregatesInput{GroupByQueueName: true, GroupByStatus: true,
		SelectCount: true, SelectMinCreatedAt: true, Status: []dbos.WorkflowStatusType{dbos.WorkflowStatusEnqueued, dbos.WorkflowStatusPending}})
	if err != nil {
		return nil, err
	}
	by := map[string]*client.QueueRow{}
	for _, q := range known { // idle ones too
		by[q] = &client.QueueRow{Name: q}
	}
	for _, r := range rows {
		q, st := r.Group["queue_name"], r.Group["status"]
		if q == nil || st == nil || r.Count == nil {
			continue
		}
		x := by[*q]
		if x == nil {
			x = &client.QueueRow{Name: *q}
			by[*q] = x
		}
		if *st == string(dbos.WorkflowStatusPending) {
			x.Running = int(*r.Count)
			continue
		}
		x.Waiting = int(*r.Count)
		if r.MinCreatedAt != nil {
			x.OldestS = int(time.Since(time.UnixMilli(*r.MinCreatedAt)) / time.Second)
		}
	}
	out := make([]client.QueueRow, 0, len(by))
	for _, x := range by {
		out = append(out, *x)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out, nil
}

// stepsQueued counts agent workflows waiting for a runner.
func stepsQueued(d dbos.Context) (int, error) {
	rows, err := dbos.GetWorkflowAggregates(d, dbos.GetWorkflowAggregatesInput{GroupByName: true, SelectCount: true,
		Name: []string{flow.WfAgent}, Status: []dbos.WorkflowStatusType{dbos.WorkflowStatusEnqueued}})
	if err != nil || len(rows) == 0 || rows[0].Count == nil {
		return 0, err
	}
	return int(*rows[0].Count), nil
}
