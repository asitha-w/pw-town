package flow

// The rounds of an investigation: its agent steps started as child agent workflows, a batch at a
// time, waited for and recorded, and the wait for a runner a step needs.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/dbos-inc/dbos-transact-golang/dbos"

	"github.com/asitha-w/pw-town/internal/inbox"
	"github.com/asitha-w/pw-town/internal/plan"
)

// agent waits for an agent workflow and writes its end to its task row (round: the judge round a
// Mayor turn counts for, 0 for a worker), as the unit agent. kind is worker or mayor (its record's
// label "role", the name records already kept use), profile the town profile or role it ran under,
// step the plan step's id (a worker's only). A parked worker's row is parked already: it is
// written when the step ends for good, unless always.
func (r *inv) agent(task, kind, profile, step string, h dbos.WorkflowHandle[StepOut], attempt, round int, always bool) (StepOut, error) {
	var out StepOut
	err := r.unit(Unit{Name: UnitAgent}, func(rec *Rec) error {
		var err error
		if out, err = stepResult(h); err != nil {
			return err
		}
		rec.Child, rec.Task = task, task
		rec.Labels["role"], rec.Labels["profile"], rec.Labels["outcome"] = kind, profile, out.Outcome
		if step != "" {
			rec.Labels["step"] = step
		}
		if out.Reason != "" {
			rec.Labels["reason"] = out.Reason
		}
		rec.Measures["attempt"], rec.Measures["round"] = float64(attempt), float64(r.round)
		if out.Outcome == "parked" && !always {
			return nil
		}
		return r.record(task, out, round)
	})
	return out, err
}

// StepDeadline bounds an agent workflow from the moment a runner takes it: longer than one Claude run
// (runner.MaxRun) and its outcome. A step whose runner died mid-run and never came back is cancelled
// by DBOS at its deadline, and the investigation sees a failed step instead of waiting for good. A step
// still on its queue has no deadline yet: it waits for a runner (awaitRunners asks you to start one).
var StepDeadline = 2 * time.Hour

// stepResult waits for a step. DBOS cancels a step at its deadline, and records that for the
// waiting investigation as an awaited workflow cancelled; that is the step failing (deadline), so
// the investigation retries or judges it as any other failure.
func stepResult(h dbos.WorkflowHandle[StepOut]) (StepOut, error) {
	out, err := h.GetResult()
	if errors.Is(err, dbos.ErrAwaitedWorkflowCancelled) {
		return StepOut{Outcome: "failed", Reason: "deadline"}, nil
	}
	return out, err
}

// startStep creates the step's task row (unclaimed) and enqueues its agent workflow.
func (r *inv) startStep(task string, in StepIn, queue, step string, attempt int, name string) (dbos.WorkflowHandle[StepOut], error) {
	_, err := dbos.RunAsStep(r.ctx, func(ctx context.Context) (bool, error) {
		scope, _ := json.Marshal(map[string]any{"connections": in.Uses})
		_, err := r.c.Pool.Exec(ctx, `insert into town.tasks (id, kind, investigation, plan_version, step, attempt, continuation, queue, profile,
			token_hash, scope, expires_at, name) values ($1, 'step', $2, $3, $4, $5, $9, $6, $7, '', $8, now() + make_interval(secs => $11), $10)
			on conflict (id) do nothing`, task, r.id, r.version, step, attempt, queue, in.Profile, scope, r.cont[step].K, name, StepDeadline.Seconds())
		return true, err
	}, dbos.WithStepName("task:"+task))
	if err != nil {
		return nil, err
	}
	return dbos.Enqueue[StepOut](r.ctx, queue, WfAgent, in, dbos.WithEnqueueWorkflowID(task), dbos.WithEnqueueTimeout(StepDeadline),
		dbos.WithEnqueueAttributes(attrs(WfAgent, r.threadID, map[string]any{"investigation": r.id, "step": step,
			"attempt": attempt, "name": name, "profile": in.Profile})))
}

// record writes a step's end to its task row (a no-op when the result route already did).
func (r *inv) record(task string, out StepOut, round int) error {
	_, err := dbos.RunAsTransaction(r.ctx, r.c.F.DS, func(ctx context.Context, tx dbos.Tx) (bool, error) {
		state := "done"
		if out.Outcome != "result" {
			state = "failed"
		}
		var res any
		if len(out.Result) > 0 {
			res = string(out.Result)
		}
		_, err := tx.Exec(ctx, `update town.tasks set state = $2, result = coalesce(result, $3::jsonb), fail_reason = $4,
			ended_at = coalesce(ended_at, now()) where id = $1 and state in ('running', 'parked')`, task, state, res, nilIfEmpty(out.Reason))
		if err == nil {
			err = inbox.ExpireTells(ctx, tx, "task:"+task) // messages it never read
		}
		if err == nil && round > 0 {
			_, err = tx.Exec(ctx, `update town.investigations set rounds = greatest(rounds, $2) where id = $1`, r.id, round)
		}
		return true, err
	}, dbos.WithStepName("end:"+task))
	return err
}

// runSteps runs ready steps until none are ready, each set of them the unit rounds: agent steps
// start together as child workflows, ask steps wait on you meanwhile, then every child is awaited.
// A failed agent step is tried once more. It returns a stop reason when a runner never came or a
// gate stopped new work.
func (r *inv) runSteps() (string, error) {
	for {
		var run []plan.Step
		skipped := false
		for _, s := range r.doc.Ready(r.status) {
			if s.Skips(r.results, r.status) {
				r.status[s.ID], skipped = plan.Skipped, true
			} else {
				run = append(run, s)
			}
		}
		if len(run) == 0 {
			if skipped {
				continue // a skipped step may make its dependents ready
			}
			return "", nil
		}
		if ok, err := r.awaitRunners(run); err != nil || !ok {
			return "no-runner", err
		}
		if err := r.unit(Unit{Name: UnitRounds, Gated: true}, func(rec *Rec) error {
			rec.Measures["round"], rec.Measures["steps"] = float64(r.round), float64(len(run))
			return r.batch(run)
		}); err != nil || r.halt != "" {
			return r.halt, err
		}
	}
}

// batch starts a set of ready steps together, waits on you for its ask steps, then awaits each
// agent step.
func (r *inv) batch(run []plan.Step) error {
	type started struct {
		s       plan.Step
		task    string
		profile string
		step    dbos.WorkflowHandle[StepOut]
	}
	var hs []started
	for _, s := range run {
		c, resume := r.cont[s.ID]
		if !resume {
			r.attempt[s.ID]++
			r.ks[s.ID] = 0
		}
		task := fmt.Sprintf("%s.%s.%d", r.id, s.ID, r.attempt[s.ID])
		if resume { // a park is not a retry: same attempt, the next continuation
			task += fmt.Sprintf(".c%d", c.K)
		}
		h := started{s: s, task: task}
		var err error
		switch s.Do {
		case plan.DoAgent:
			inputs := map[string]any{}
			for _, a := range s.After {
				if res, ok := r.results[a]; ok {
					inputs[a] = res
				}
			}
			set := r.c.capped(s.Settings(r.c.Town))
			profile := "worker"
			if s.Agent != nil && s.Agent.Name != "" {
				profile = s.Agent.Name
			}
			if role, ok := r.c.Town.Roles[s.Role]; ok { // the task row shows the role; the role may name its model
				profile = role.Name
				if role.Model != "" {
					set.Model = role.Model
				}
			}
			prompt := plan.WorkerPrompt(r.doc.Goal, s, inputs, r.known, r.threadID, r.cfg)
			if resume {
				prompt = c.Prompt
			} else {
				r.prompts[s.ID] = prompt
			}
			h.profile = profile
			h.step, err = r.startStep(task, StepIn{Task: task, Kind: "worker", Prompt: prompt,
				Profile: profile, Settings: set, Uses: s.Uses}, s.Queue, s.ID, r.attempt[s.ID], s.Name)
			delete(r.cont, s.ID)
		}
		if err != nil {
			return err
		}
		if s.Do != plan.DoAsk { // an ask step has no child workflow: it waits on you below
			hs = append(hs, h)
		}
	}
	for _, s := range run {
		if s.Do != plan.DoAsk {
			continue
		}
		reply, timedOut, err := r.wait("question", s.Question, MsgReply, r.set.QuestionTimeout, "fail")
		if err != nil {
			return err
		}
		if timedOut {
			r.status[s.ID], r.fails[s.ID] = plan.Failed, "no-reply"
		} else {
			r.status[s.ID], r.results[s.ID] = plan.Finished, map[string]any{"finding": reply, "confidence": 1.0, "by": "overseer"}
		}
	}
	for _, h := range hs {
		out, err := r.agent(h.task, "worker", h.profile, h.s.ID, h.step, r.attempt[h.s.ID], 0, false)
		if err != nil {
			return err
		}
		if out.Outcome == "parked" { // the task row is parked already (pw question); the judge sees it
			r.status[h.s.ID] = plan.Parked
			r.parks[h.s.ID] = parked{Park: plan.Park{Question: out.Question, Notes: out.Notes, Options: out.Options}, Task: h.task}
			continue
		}
		var res map[string]any
		if out.Outcome == "result" && json.Unmarshal(out.Result, &res) == nil {
			r.status[h.s.ID], r.results[h.s.ID] = plan.Finished, res
		} else if r.attempt[h.s.ID] < 2 {
			delete(r.status, h.s.ID) // ready again: the one retry
		} else {
			r.status[h.s.ID], r.fails[h.s.ID] = plan.Failed, out.Reason
		}
	}
	return nil
}

// awaitRunners checks that every connection the steps need has a live runner; if one has not, the
// Thread waits on you (start it) and the check runs again when a runner heartbeats.
func (r *inv) awaitRunners(steps []plan.Step) (bool, error) {
	for {
		missing, err := dbos.RunAsStep(r.ctx, func(ctx context.Context) ([]string, error) {
			var need []string
			for _, s := range steps {
				if s.Do == plan.DoAgent && !slices.Contains(need, s.Queue) {
					need = append(need, s.Queue)
				}
			}
			var missing []string
			err := r.c.Pool.QueryRow(ctx, `select coalesce(array_agg(q), '{}') from unnest($1::text[]) q where not exists (select 1
				from town.defs r where r.kind = 'runner' and r.doc->'serves' ? q and (r.live->>'seen')::timestamptz > now() - interval '60 seconds')`, need).Scan(&missing)
			return missing, err
		}, dbos.WithStepName("runners"))
		if err != nil || len(missing) == 0 {
			return err == nil, err
		}
		_, timedOut, err := r.wait("runner", "Start the runner that serves these queues: pw up\n"+RunnerNeeds+strings.Join(missing, " "),
			MsgRunner, 24*time.Hour, "fail")
		if err != nil || timedOut {
			return false, err
		}
	}
}

// RunnerNeeds starts the line of a runner row's body that names the queues it waits for; the
// heartbeat handler reads it to wake the investigation.
const RunnerNeeds = "Needs: "
