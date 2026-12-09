package flow

// The one wrapper every unit of a core workflow runs through. It checks the town's gate before a
// unit that starts agent work, runs the unit, and writes the unit's town.record record as a
// recorded transaction of its own, so a replay after a crash finds it written and writes nothing
// twice. The record holds names, timings and costs only: never a prompt, an answer, a finding or
// a secret.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/dbos-inc/dbos-transact-golang/dbos"
	"github.com/jackc/pgx/v5"

	"github.com/asitha-w/pw-town/internal/runes"
)

// run is one run of a core workflow as the wrapper sees it. It lives only as long as the call,
// like the workflow's other state: its counters come back the same on a replay.
type run struct {
	c        *Core
	ctx      dbos.Context
	wf       string // the workflow's DBOS name (WfWork, WfIntake, ...)
	threadID string
	watch    string // the watch the work is for, for limits.watch_day_usd and the records' labels
	units    int    // units run: names each record's step
	gates    int    // gates checked: names each gate's step
	halt     string // why the last gate stopped new work (HaltKill, HaltSpend)
}

// Unit is one unit as the wrapper runs it.
type Unit struct {
	Name  string
	Gated bool // the town's gate (kill switch, day spend) is checked first; a halt skips the body
}

// Rec is what a unit's body adds to its record.
type Rec struct {
	Labels   map[string]any     // words to group by
	Measures map[string]float64 // numbers to add up
	Child    string             // a child workflow whose DBOS timing is the unit's (agent, script)
	Task     string             // a task whose recorded usage is the unit's cost
}

// unit runs body as the unit u and records it. A body that returns an error leaves no record: the
// workflow fails there, and DBOS holds the error.
func (w *run) unit(u Unit, body func(*Rec) error) error {
	first, err := dbos.GetStepID(w.ctx)
	if err != nil {
		return err
	}
	rec := &Rec{Labels: map[string]any{}, Measures: map[string]float64{}}
	if u.Gated {
		why, err := w.gate()
		if err != nil {
			return err
		}
		if why != "" {
			rec.Labels["outcome"], rec.Labels["reason"] = "halted", why
			return w.write(u, rec, first)
		}
	}
	if err := body(rec); err != nil {
		return err
	}
	if w.c.Hook != nil {
		w.c.Hook("unit:" + u.Name)
	}
	return w.write(u, rec, first)
}

// gate is Halt as a saved step of the workflow.
func (w *run) gate() (string, error) {
	w.gates++
	why, err := dbos.RunAsTransaction(w.ctx, w.c.F.DS, func(ctx context.Context, tx dbos.Tx) (string, error) {
		return w.c.Halt(ctx, tx, w.watch)
	}, dbos.WithStepName(fmt.Sprintf("gate:%d", w.gates)))
	w.halt = why
	return why, err
}

// write writes the unit's record in one recorded transaction. Its timing comes from DBOS: from
// the start of the unit's first step to now, or, for a unit that waited on a child workflow, the
// child's time on its queue and its run. Both are read before the transaction, on every replay
// too; only a first run writes them.
func (w *run) write(u Unit, rec *Rec, first int) error {
	w.units++
	wf, err := dbos.GetWorkflowID(w.ctx)
	if err != nil {
		return err
	}
	last, _ := dbos.GetStepID(w.ctx)
	labels, measures := w.timing(u, rec, wf, first, last)
	_, err = dbos.RunAsTransaction(w.ctx, w.c.F.DS, func(ctx context.Context, tx dbos.Tx) (bool, error) {
		if rec.Task != "" {
			var model *string
			var usd float64
			var in, out int64
			if err := tx.QueryRow(ctx, `select max(labels->>'model'), coalesce(sum((measures->>'cost_usd')::float8), 0),
				coalesce(sum((measures->>'tokens_in')::bigint), 0)::bigint, coalesce(sum((measures->>'tokens_out')::bigint), 0)::bigint
				from town.record where kind = $2 and run = $1`, rec.Task, RecordCost).Scan(&model, &usd, &in, &out); err != nil {
				return false, err
			}
			measures["cost_usd"], measures["tokens_in"], measures["tokens_out"] = usd, float64(in), float64(out)
			var tools map[string]float64 // the run's calls by tool, as its runner reported them (counts only)
			if err := tx.QueryRow(ctx, `select coalesce(progress->'tools', '{}') from town.tasks where id = $1`, rec.Task).Scan(&tools); err != nil && !errors.Is(err, pgx.ErrNoRows) {
				return false, err
			}
			for k, n := range tools {
				measures["tool:"+k] = n
			}
			if model != nil {
				labels["model"] = *model
			}
		}
		lj, _ := json.Marshal(labels)
		mj, _ := json.Marshal(measures)
		_, err := tx.Exec(ctx, `insert into town.record (kind, name, work, run, labels, measures)
			values ($1, $2, nullif($3, ''), $4, $5, $6)`, RecordUnit, u.Name, w.threadID, wf, lj, mj)
		return err == nil, err
	}, dbos.WithStepName(fmt.Sprintf("telemetry:%s:%d", u.Name, w.units)))
	return err
}

// timing is the record's labels and measures with the workflow, the steps it spans and its time.
func (w *run) timing(u Unit, rec *Rec, wf string, first, last int) (map[string]any, map[string]float64) {
	labels, measures := map[string]any{"workflow": w.wf}, map[string]float64{}
	for k, v := range rec.Labels {
		if s, ok := v.(string); ok {
			v = runes.Cut(s, 80, "")
		}
		labels[k] = v
	}
	if why, ok := rec.Labels["reason"].(string); ok { // a reason is a word: what follows a colon may quote anything
		labels["reason"] = runes.Cut(strings.TrimSpace(strings.SplitN(why, ":", 2)[0]), 40, "")
	}
	for k, v := range rec.Measures {
		measures[k] = v
	}
	if w.watch != "" {
		labels["watch"] = w.watch
	}
	// the steps the unit took, so a trace can put DBOS's steps under their unit
	measures["steps_from"], measures["steps_to"] = float64(first+1), float64(last)
	ms := func(d time.Duration) float64 { return float64(max(d, 0).Milliseconds()) }
	if rec.Child != "" {
		ws, err := dbos.ListWorkflows(w.c.F.Ctx, dbos.WithFilterWorkflowIDs(rec.Child), dbos.WithFilterLoadInput(false), dbos.WithFilterLoadOutput(false))
		if err == nil && len(ws) == 1 {
			s := ws[0]
			end := s.CompletedAt
			if end.IsZero() {
				end = s.UpdatedAt
			}
			started := s.StartedAt
			if started.IsZero() { // never taken off its queue
				started = end
			}
			measures["waited_ms"], measures["ran_ms"] = ms(started.Sub(s.CreatedAt)), ms(end.Sub(started))
			measures["attempts"] = float64(s.Attempts)
			labels["queue"], labels["runner"] = s.QueueName, s.ExecutorID
		}
		return labels, measures
	}
	took := time.Duration(0)
	if last > first {
		if at := stepStart(w.c.F.Ctx, wf, first+1); !at.IsZero() {
			took = time.Since(at)
		}
	}
	key := "ran_ms"
	if u.Name == UnitAsk { // a unit that waits on a person: its time is time parked
		key = "waited_ms"
	}
	measures[key] = ms(took)
	return labels, measures
}

// stepStart is when the workflow's step id started, zero when it has no such step. DBOS reads
// steps by offset, and ids have gaps (a Recv that found its message waiting skips its timeout's
// step), so step id is at offset id or before it: the steps just before it are read, and all of
// them only when more than stepGaps ids before it were skipped.
func stepStart(d dbos.Context, wf string, id int) time.Time {
	from := max(id-stepGaps, 0)
	steps, err := dbos.GetWorkflowSteps(d, wf, dbos.WithStepsLoadOutput(false), dbos.WithStepsOffset(from), dbos.WithStepsLimit(id-from+1))
	if err == nil && from > 0 && (len(steps) == 0 || steps[0].StepID > id) {
		steps, err = dbos.GetWorkflowSteps(d, wf, dbos.WithStepsLoadOutput(false))
	}
	for _, s := range steps {
		if err == nil && s.StepID == id {
			return s.StartedAt
		}
	}
	return time.Time{}
}

var stepGaps = 64

// tag sets the workflow's own DBOS attributes from inside it, a recorded step: for a workflow a
// schedule starts, which takes none at its start.
func (w *run) tag(more map[string]any) error {
	wf, err := dbos.GetWorkflowID(w.ctx)
	if err != nil {
		return err
	}
	return dbos.SetWorkflowAttributes(w.ctx, wf, attrs(w.wf, w.threadID, more), dbos.WithMergeAttributes())
}

// attrs are the DBOS attributes every workflow carries: its kind and, when it has one, its Thread.
func attrs(kind, threadID string, more map[string]any) map[string]any {
	a := map[string]any{"kind": kind}
	if threadID != "" {
		a["thread"] = threadID
	}
	for k, v := range more {
		a[k] = v
	}
	return a
}
