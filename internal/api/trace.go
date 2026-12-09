package api

import (
	"cmp"
	"context"
	"encoding/json"
	"slices"
	"strings"
	"time"

	"github.com/dbos-inc/dbos-transact-golang/dbos"
	"github.com/jackc/pgx/v5"

	"github.com/asitha-w/pw-town/internal/api/client"
	"github.com/asitha-w/pw-town/internal/flow"
)

// maxTrace caps the workflows of the Thread a trace reads in full: its newest. A watch's or job's own
// Thread gains some every tick; the older ones are counted, not shown.
var maxTrace = 40

// trace is the run trace of a Thread, read from DBOS through its client and from town.telemetry:
// the workflows whose thread attribute is the Thread, the ancestors that led there from another Thread
// (on a finding's Thread: the watch's intake, probe and fire), and under each its recorded steps,
// grouped by the unit whose record spans them. Per load: one ListWorkflows by attribute (the
// newest maxTrace; one count of the Thread's workflows when there are that many), one per
// level of ancestors (at most three), one GetWorkflowSteps per workflow, one ListWorkflows with the
// inputs of its agent runs (what each was given), and two queries on the
// town's tables (the unit records, the open inbox rows that wait on a person).
func (s *Server) trace(ctx context.Context, threadID string) (client.Trace, error) {
	tr := client.Trace{Rows: []client.TraceRow{}, Kept: s.keptDays()}
	if s.Core == nil || s.Core.F == nil {
		return tr, nil
	}
	d := s.Core.F.Ctx
	opt := []dbos.ListWorkflowsOption{dbos.WithFilterLoadInput(false), dbos.WithFilterLoadOutput(false)}
	ws, err := dbos.ListWorkflows(d, append(opt, dbos.WithFilterAttributes(map[string]any{"thread": threadID}), dbos.WithFilterSortDesc(), dbos.WithFilterLimit(maxTrace))...)
	if err != nil {
		return tr, err
	}
	if len(ws) == maxTrace {
		n, err := dbos.GetWorkflowAggregates(d, dbos.GetWorkflowAggregatesInput{GroupByStatus: true, SelectCount: true, Attributes: map[string]any{"thread": threadID}})
		if err != nil {
			return tr, err
		}
		for _, a := range n {
			tr.Older += int(*cmp.Or(a.Count, new(int64)))
		}
	}
	by := map[string]dbos.WorkflowStatus{}
	for _, w := range ws {
		by[w.ID] = w
	}
	for range 3 { // the ancestors in another Thread
		var up []string
		for _, w := range by {
			if p := w.ParentWorkflowID; p != "" && by[p].ID == "" && !slices.Contains(up, p) {
				up = append(up, p)
			}
		}
		if len(up) == 0 {
			break
		}
		ps, err := dbos.ListWorkflows(d, append(opt, dbos.WithFilterWorkflowIDs(up...))...)
		if err != nil {
			return tr, err
		}
		for _, p := range ps {
			by[p.ID] = p
		}
	}
	for _, w := range by { // an ancestor may be of the Thread too: shown, so not older
		if tr.Older > 0 && w.Attributes["thread"] == threadID {
			tr.Older--
		}
	}
	if len(by) == 0 {
		err = s.Pool.QueryRow(ctx, `select exists (select 1 from town.investigations where thread_id = $1)`, threadID).Scan(&tr.Old)
		return tr, err
	}
	ids, agents := make([]string, 0, len(by)), []string{}
	for id, w := range by {
		ids = append(ids, id)
		if w.Name == flow.WfAgent {
			agents = append(agents, id)
		}
	}
	recs, err := s.unitRecords(ctx, ids)
	if err != nil {
		return tr, err
	}
	given, err := s.givens(agents) // the agent runs' inputs: their prompts, read only here
	if err != nil {
		return tr, err
	}
	asks := map[string]string{} // workflow id → the kind of the open row it waits on a person for
	rows, err := s.Pool.Query(ctx, `select split_part(wait_key, ':', 1), case when message = 'plan' then 'plan' else 'question' end from town.inbox
		where state = 'open' and kind = 'direction' and (message = 'plan' or message like 'reply:%')
		and split_part(wait_key, ':', 1) = any($1)`, ids)
	if err != nil {
		return tr, err
	}
	for rows.Next() {
		var id, kind string
		if rows.Scan(&id, &kind) == nil {
			asks[id] = kind
		}
	}
	rows.Close()
	kids := map[string][]dbos.WorkflowStatus{}
	for _, w := range by {
		p := w.ParentWorkflowID
		if by[p].ID == "" {
			p = ""
		}
		kids[p] = append(kids[p], w)
	}
	var walk func(parent string, depth int) error
	walk = func(parent string, depth int) error {
		ch := kids[parent]
		slices.SortFunc(ch, func(a, b dbos.WorkflowStatus) int { return a.CreatedAt.Compare(b.CreatedAt) })
		for _, w := range ch {
			row, err := traceRow(d, w, recs[w.ID], kids[w.ID], asks[w.ID])
			if err != nil {
				return err
			}
			row.Depth, row.Given = depth, given[w.ID]
			tr.Rows = append(tr.Rows, row)
			if err := walk(w.ID, depth+1); err != nil {
				return err
			}
		}
		return nil
	}
	if err := walk("", 0); err != nil {
		return tr, err
	}
	return tr, s.steer(ctx, tr.Rows)
}

// steer sets each row's controls from its investigation's state (one query).
func (s *Server) steer(ctx context.Context, rows []client.TraceRow) error {
	var ids []string
	for _, r := range rows {
		ids = append(ids, r.ID, strings.TrimSuffix(r.ID, ".later"))
	}
	invs := map[string]invState{}
	q, err := s.Pool.Query(ctx, `select id, thread_id, outcome is null, coalesce(stop_reason, '') from town.investigations where id = any($1)`, ids)
	if err != nil {
		return err
	}
	var id string
	var x invState
	if _, err := pgx.ForEachRow(q, []any{&id, &x.Thread, &x.Open, &x.Reason}, func() error {
		invs[id] = x
		return nil
	}); err != nil {
		return err
	}
	for i := range rows {
		rows[i].Controls = traceControls(rows[i], invs)
	}
	return nil
}

// unitRec is one unit's town.telemetry record as the trace reads it.
type unitRec struct {
	name     string
	from, to int
	labels   map[string]any
	measures map[string]float64
}

func (s *Server) unitRecords(ctx context.Context, runs []string) (map[string][]unitRec, error) {
	rows, err := s.Pool.Query(ctx, `select run, name, labels, measures from town.telemetry where kind = $1 and run = any($2) order by id`, flow.TelemetryUnit, runs)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string][]unitRec{}
	for rows.Next() {
		var run string
		var r unitRec
		var lj, mj []byte
		if err := rows.Scan(&run, &r.name, &lj, &mj); err != nil {
			return nil, err
		}
		json.Unmarshal(lj, &r.labels)
		json.Unmarshal(mj, &r.measures)
		r.from, r.to = int(r.measures["steps_from"]), int(r.measures["steps_to"])
		out[run] = append(out[run], r)
	}
	return out, rows.Err()
}

// traceRow is one workflow with its steps under its units, and what it waits on.
func traceRow(d dbos.Context, w dbos.WorkflowStatus, recs []unitRec, kids []dbos.WorkflowStatus, ask string) (client.TraceRow, error) {
	row := client.TraceRow{ID: w.ID, Name: w.Name, Status: strings.ToLower(string(w.Status)), Queue: w.QueueName, Runner: w.ExecutorID,
		Start: cmp.Or(w.StartedAt, w.CreatedAt)}
	end := w.CompletedAt
	if end.IsZero() {
		end = time.Now()
	}
	row.Ms = max(end.Sub(row.Start), 0).Milliseconds()
	switch w.Status {
	case dbos.WorkflowStatusDelayed:
		at := w.DelayUntil
		row.FiresAt, row.Waiting, row.Ms = &at, "its time", 0
	case dbos.WorkflowStatusEnqueued:
		row.Waiting, row.Ms = "a place on queue "+w.QueueName, 0
	case dbos.WorkflowStatusPending:
		switch {
		case ask != "":
			row.Waiting = "a person (" + ask + ")"
		default:
			for _, k := range kids {
				if k.Status == dbos.WorkflowStatusPending || k.Status == dbos.WorkflowStatusEnqueued || k.Status == dbos.WorkflowStatusDelayed {
					row.Waiting = k.Name + " " + k.ID
				}
			}
		}
	}
	steps, err := dbos.GetWorkflowSteps(d, w.ID, dbos.WithStepsLoadOutput(false))
	if err != nil {
		return row, err
	}
	unit := func(r unitRec) client.TraceUnit {
		u := client.TraceUnit{Name: r.name, USD: r.measures["cost_usd"], Ms: int64(r.measures["ran_ms"] + r.measures["waited_ms"])}
		for k, dst := range map[string]*string{"outcome": &u.Outcome, "role": &u.Kind, "profile": &u.Profile} {
			*dst, _ = r.labels[k].(string)
		}
		return u
	}
	// in step order: a unit where its first step is, the steps outside any unit in groups of their own
	var units []client.TraceUnit
	at := map[int]int{} // record → its place in units
	for _, st := range steps {
		x := client.TraceStep{ID: st.StepID, Name: st.StepName, Start: st.StartedAt, Error: st.Error != nil}
		if !st.CompletedAt.IsZero() && !st.StartedAt.IsZero() {
			x.Ms = st.CompletedAt.Sub(st.StartedAt).Milliseconds()
		}
		i := slices.IndexFunc(recs, func(r unitRec) bool { // the unit's steps, and the step that wrote its record
			return st.StepID >= r.from && (st.StepID <= r.to || st.StepID == r.to+1 && strings.HasPrefix(st.StepName, "telemetry:"))
		})
		j, ok := at[i]
		switch {
		case i >= 0 && !ok:
			units, at[i], j = append(units, unit(recs[i])), len(units), len(units)
		case i < 0 && (len(units) == 0 || units[len(units)-1].Name != ""): // a unit's name is never ""
			units, j = append(units, client.TraceUnit{}), len(units)
		case i < 0:
			j = len(units) - 1
		}
		units[j].Steps = append(units[j].Steps, x)
	}
	row.Units = units
	return row, nil
}
