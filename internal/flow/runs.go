package flow

// A Work's runs: the Mayor's turns and the workers of its plan, each an agent workflow started as
// a direct child of the Work, so DBOS lists a Work's runs by their parent. A run's readable id
// (run-<n>) is issued in the step before it starts, and the Work's row shows it running until it
// ends (progress).

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/dbos-inc/dbos-transact-golang/dbos"

	"github.com/asitha-w/pw-town/internal/plan"
)

// StepDeadline bounds an agent workflow from the moment a runner takes it: longer than one Claude
// run (runner.MaxRun) and its outcome. DBOS cancels a run whose runner died at its deadline, and the
// Work sees it fail.
var StepDeadline = 2 * time.Hour

// checked is a plan, or why it was refused, as a saved step: the checks read town.yaml.
type checked struct {
	Doc *plan.Doc
	Err string
}

// startRun issues the run's id, shows it on the Work's row and enqueues its agent workflow.
func (w *works) startRun(wf string, in StepIn, queue, step string, attempt int, name string) (dbos.WorkflowHandle[StepOut], error) {
	in.Run = wf
	run, err := dbos.RunAsStep(w.ctx, func(ctx context.Context) (string, error) {
		var run string
		err := w.c.Pool.QueryRow(ctx, `select coalesce(town.id_of('run', $1), town.issue('run', $1))`, wf).Scan(&run)
		if err == nil {
			_, err = w.c.Pool.Exec(ctx, `update town.work set progress = progress || jsonb_build_object($2::text, jsonb_build_object('run', $3::text,
				'name', $4::text, 'profile', $5::text, 'at', now())) where id = $1`, w.work, wf, run, name, in.Profile)
		}
		return run, err
	}, dbos.WithStepName("run:"+wf))
	if err != nil {
		return nil, err
	}
	return dbos.Enqueue[StepOut](w.ctx, queue, WfAgent, in, dbos.WithEnqueueWorkflowID(wf), dbos.WithEnqueueTimeout(StepDeadline),
		dbos.WithEnqueueAttributes(attrs(WfAgent, w.work, map[string]any{"run": run, "step": step, "attempt": attempt, "name": name,
			"profile": in.Profile, "uses": in.Uses})))
}

// awaitRun waits for a run as the unit agent and takes it off the Work's row. DBOS cancels a run at
// its deadline and reports it as an awaited workflow cancelled: that is the run failing.
func (w *works) awaitRun(wf, kind, profile, step string, h dbos.WorkflowHandle[StepOut], attempt int) (StepOut, error) {
	var out StepOut
	err := w.unit(Unit{Name: UnitAgent}, func(rec *Rec) error {
		var err error
		out, err = h.GetResult()
		if errors.Is(err, dbos.ErrAwaitedWorkflowCancelled) {
			out, err = StepOut{Outcome: "failed", Reason: "deadline"}, nil
		}
		if err != nil {
			return err
		}
		rec.Child, rec.Run = wf, wf
		rec.Labels["role"], rec.Labels["profile"], rec.Labels["outcome"] = kind, profile, out.Outcome
		if step != "" {
			rec.Labels["step"] = step
		}
		if out.Reason != "" {
			rec.Labels["reason"] = out.Reason
		}
		rec.Measures["attempt"], rec.Measures["round"] = float64(attempt), float64(w.round)
		_, err = dbos.RunAsStep(w.ctx, func(ctx context.Context) (bool, error) {
			_, err := w.c.Pool.Exec(ctx, `update town.work set progress = progress - $2 where id = $1`, w.work, wf)
			return true, err
		}, dbos.WithStepName("end:"+wf))
		return err
	})
	return out, err
}

// mayorPlan is the first Mayor turn; when it gives no valid plan, the overseer is asked for one
// (YAML), up to three times; a reply of stop gives none.
func (w *works) mayorPlan() (*plan.Doc, error) {
	w.setState(PhasePlanning, nil)
	t, err := w.mayorTurn(plan.PlanPrompt(w.brief), 0)
	if err != nil || w.halt != "" {
		return nil, err
	}
	why := "The Mayor's planning turn failed."
	if t != nil && t.Plan != nil {
		v, err := w.check("plan-check", func() (*plan.Doc, error) { return t.Plan, t.Plan.Validate(w.c.Town) })
		if err != nil || v.Err == "" {
			return v.Doc, err
		}
		why = "The Mayor's plan was refused: " + v.Err
	}
	for i := range 3 {
		r, timedOut, err := w.ask(why+"\nReply with a plan (YAML: goal, steps), or stop.", nil, 7*24*time.Hour)
		if err != nil || timedOut || r.From == FromNews || strings.TrimSpace(r.Text) == "stop" {
			return nil, err
		}
		p, err := w.check(fmt.Sprintf("plan-parse:%d", i), func() (*plan.Doc, error) { return plan.Parse([]byte(r.Text), w.c.Town) })
		if err != nil || p.Err == "" {
			return p.Doc, err
		}
		why = p.Err
	}
	return nil, nil
}

// check runs a plan check that reads town.yaml as a saved step: a replay gets the same outcome
// and the same plan (the checks fill defaults) whatever town.yaml says by then.
func (w *works) check(name string, f func() (*plan.Doc, error)) (checked, error) {
	return dbos.RunAsStep(w.ctx, func(context.Context) (checked, error) {
		d, err := f()
		if err != nil {
			return checked{Err: err.Error()}, nil
		}
		return checked{Doc: d}, nil
	}, dbos.WithStepName(name))
}

// name is <domain>-<goal> for an agent step the plan did not name. The domain is the Work's watch,
// else the first system it is about, else the first connection the step uses. The goal is the
// finding's key for a watch's responder, the step id when it is a word, else the first words of
// the prompt.
func (w *works) name(id, prompt string, uses []string) string {
	domain, goal := w.watch, id
	for _, n := range w.brief.Nodes {
		if s, ok := strings.CutPrefix(n, "system/"); ok && domain == "" {
			domain = s
		}
	}
	if domain == "" {
		domain = cmp.Or(strings.Join(uses[:min(len(uses), 1)], ""), "town")
	}
	switch {
	case w.watch != "" && id == "respond":
		goal = w.in.Key
	case len(id) < 3:
		goal = strings.Join(strings.Fields(prompt)[:min(len(strings.Fields(prompt)), 5)], " ")
	}
	return plan.AgentName(domain, goal)
}

// mayorTurn runs one Mayor turn (plan or judge) with one retry, each attempt the unit judge; nil
// means both attempts failed or gave no turn, or a gate stopped it (w.halt).
func (w *works) mayorTurn(prompt string, round int) (*plan.Turn, error) {
	for range 2 {
		var t *plan.Turn
		err := w.unit(Unit{Name: UnitJudge, Gated: true}, func(rec *Rec) error {
			w.turns++
			wf := fmt.Sprintf("%s.mayor.%d", w.work, w.turns)
			h, err := w.startRun(wf, StepIn{Kind: "mayor", Prompt: prompt, Profile: "mayor", Settings: w.c.capped(w.c.Town.AgentSettings("mayor"))},
				QueueStaff, "mayor", 1, w.name(fmt.Sprintf("mayor-turn-%d", w.turns), "", nil))
			if err != nil {
				return err
			}
			out, err := w.awaitRun(wf, "mayor", "mayor", "", h, 1)
			if err != nil {
				return err
			}
			var turn plan.Turn
			rec.Labels["turn"], rec.Labels["outcome"] = map[bool]string{true: "plan", false: "judge"}[round == 0], "no-turn"
			rec.Measures["round"] = float64(round)
			if out.Outcome == "result" && json.Unmarshal(out.Result, &turn) == nil {
				t, rec.Labels["outcome"] = &turn, verdictLabel(cmp.Or(turn.Verdict, "plan"))
			}
			return nil
		})
		if err != nil || w.halt != "" || t != nil {
			return t, err
		}
	}
	return nil, nil
}

// verdictLabel is a Mayor verdict as a record's label: only the words the workflow acts on, so a
// model's free text never reaches a label.
func verdictLabel(v string) string {
	switch v {
	case "plan", "answer", "more", "ask", "later":
		return v
	}
	return "other"
}

// runSteps runs ready steps until none are ready, each set of them the unit rounds: agent steps
// start together as child workflows, ask steps wait on the overseer meanwhile, then every child is
// awaited. A failed agent step is tried once more. It returns a stop reason when a runner never
// came or a gate stopped new work.
func (w *works) runSteps() (string, error) {
	for {
		var run []plan.Step
		skipped := false
		for _, s := range w.doc.Ready(w.status) {
			if s.Skips(w.results, w.status) {
				w.status[s.ID], skipped = plan.Skipped, true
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
		if ok, err := w.awaitRunners(run); err != nil || !ok {
			return "no-runner", err
		}
		if err := w.unit(Unit{Name: UnitRounds, Gated: true}, func(rec *Rec) error {
			rec.Measures["round"], rec.Measures["steps"] = float64(w.round), float64(len(run))
			return w.batch(run)
		}); err != nil || w.halt != "" {
			return w.halt, err
		}
	}
}

// batch starts a set of ready steps together, waits on the overseer for its ask steps, then awaits
// each agent step. A worker that asked a question (pw question) ended parked: the overseer is asked
// it, and the step runs again with the question and the reply in its prompt.
func (w *works) batch(run []plan.Step) error {
	type started struct {
		s       plan.Step
		wf      string
		profile string
		h       dbos.WorkflowHandle[StepOut]
	}
	var hs []started
	for _, s := range run {
		if s.Do != plan.DoAgent {
			continue
		}
		prompt, resume := w.cont[s.ID]
		if !resume {
			w.attempt[s.ID]++
		}
		wf := fmt.Sprintf("%s.%s.%d", w.work, s.ID, w.attempt[s.ID])
		if resume {
			wf += fmt.Sprintf(".c%d", len(w.qa))
		}
		inputs := map[string]any{}
		for _, a := range s.After {
			if res, ok := w.results[a]; ok {
				inputs[a] = res
			}
		}
		set := w.c.capped(s.Settings(w.c.Town))
		profile := "worker"
		if s.Agent != nil && s.Agent.Name != "" {
			profile = s.Agent.Name
		}
		if role, ok := w.c.Town.Roles[s.Role]; ok { // the run shows the role; the role may name its model
			profile = role.Name
			if role.Model != "" {
				set.Model = role.Model
			}
		}
		if !resume {
			prompt = plan.WorkerPrompt(w.doc.Goal, s, inputs, w.brief.Known, w.work, w.c.Town)
			w.prompts[s.ID] = prompt
		}
		delete(w.cont, s.ID)
		h, err := w.startRun(wf, StepIn{Kind: "worker", Prompt: prompt, Profile: profile, Settings: set, Uses: s.Uses}, s.Queue, s.ID, w.attempt[s.ID], s.Name)
		if err != nil {
			return err
		}
		hs = append(hs, started{s: s, wf: wf, profile: profile, h: h})
	}
	for _, s := range run {
		if s.Do != plan.DoAsk {
			continue
		}
		r, timedOut, err := w.ask(s.Question, nil, w.set.QuestionTimeout)
		if err != nil {
			return err
		}
		if timedOut || r.From == FromNews {
			w.status[s.ID], w.fails[s.ID] = plan.Failed, "no-reply"
		} else {
			w.status[s.ID], w.results[s.ID] = plan.Finished, map[string]any{"finding": r.Text, "confidence": 1.0, "by": "overseer"}
		}
	}
	for _, h := range hs {
		out, err := w.awaitRun(h.wf, "worker", h.profile, h.s.ID, h.h, w.attempt[h.s.ID])
		if err != nil {
			return err
		}
		if out.Outcome == "parked" {
			if err := w.parked(h.s.ID, out); err != nil {
				return err
			}
			continue
		}
		var res map[string]any
		if out.Outcome == "result" && json.Unmarshal(out.Result, &res) == nil {
			w.status[h.s.ID], w.results[h.s.ID] = plan.Finished, res
		} else if w.attempt[h.s.ID] < 2 {
			delete(w.status, h.s.ID) // ready again: the one retry
		} else {
			w.status[h.s.ID], w.fails[h.s.ID] = plan.Failed, out.Reason
		}
	}
	return nil
}

// parked asks the overseer a worker's question; the step is then ready again, its prompt the
// first one with the question and the reply (or, past the timeout, the town's assumption).
func (w *works) parked(id string, out StepOut) error {
	r, timedOut, err := w.ask("A worker asks: "+out.Question+"\n\nIts notes: "+out.Notes, out.Options, w.set.QuestionTimeout)
	if err != nil {
		return err
	}
	from := "session"
	switch {
	case r.From == FromNews || timedOut && w.set.OnTimeout == "fail":
		w.status[id], w.fails[id] = plan.Failed, "no-reply"
		return nil
	case timedOut:
		from, r.Text = "timeout", fmt.Sprintf("No reply within %s. Proceed on your best assumption, state the assumption in your finding and lower your confidence.", w.set.QuestionTimeout)
	}
	at, err := dbos.RunAsStep(w.ctx, func(context.Context) (time.Time, error) { return time.Now().UTC(), nil }, dbos.WithStepName(fmt.Sprintf("replied:%s:%d", id, w.waits)))
	if err != nil {
		return err
	}
	w.qa = append(w.qa, plan.Exchange{Question: out.Question, Reply: r.Text})
	w.cont[id] = plan.ContinuationPrompt(w.prompts[id], plan.Park{Question: out.Question, Notes: out.Notes, Options: out.Options}, from, at, r.Text, nil)
	delete(w.status, id)
	return nil
}

// awaitRunners checks that every queue the steps need has a live runner; if one has not, the
// overseer is asked to start it, and the check runs again when they reply.
func (w *works) awaitRunners(steps []plan.Step) (bool, error) {
	for i := 0; ; i++ {
		missing, err := dbos.RunAsStep(w.ctx, func(ctx context.Context) ([]string, error) {
			var need []string
			for _, s := range steps {
				if s.Do == plan.DoAgent && !slices.Contains(need, s.Queue) {
					need = append(need, s.Queue)
				}
			}
			var missing []string
			err := w.c.Pool.QueryRow(ctx, `select coalesce(array_agg(q), '{}') from unnest($1::text[]) q where not exists (select 1
				from town.defs r where r.kind = 'runner' and r.doc->'serves' ? q and (r.live->>'seen')::timestamptz > now() - interval '60 seconds')`, need).Scan(&missing)
			return missing, err
		}, dbos.WithStepName(fmt.Sprintf("runners:%d", i)))
		if err != nil || len(missing) == 0 {
			return err == nil, err
		}
		r, timedOut, err := w.ask("Start the runner that serves these queues (pw up), then reply started: "+strings.Join(missing, " "),
			[]string{"started", "stop"}, 24*time.Hour)
		if err != nil || timedOut || r.Text != "started" {
			return false, err
		}
	}
}
