package flow

// The Mayor's turns in an investigation: the first plan (and the wait for one from you when it
// gives none), each turn as a child agent workflow, the plan checks, and the names of steps.

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/dbos-inc/dbos-transact-golang/dbos"

	"github.com/asitha-w/pw-town/internal/plan"
)

// mayorPlan is the first Mayor turn; when it gives no valid plan, the Thread waits on you for one
// (pw plan submit), up to three times; pw work stop ends the investigation (no-plan).
func (r *inv) mayorPlan() (*plan.Doc, error) {
	t, err := r.mayorTurn(plan.PlanPrompt(r.brief), 0)
	if err != nil || r.halt != "" {
		return nil, err
	}
	why := "The Mayor's planning turn failed."
	if t != nil && t.Plan != nil {
		v, err := r.check("plan-check", func() (*plan.Doc, error) { return t.Plan, t.Plan.Validate(r.cfg) })
		if err != nil {
			return nil, err
		}
		if v.Err == "" {
			return v.Doc, nil
		}
		why = "The Mayor's plan was refused: " + v.Err
	}
	for i := range 3 {
		reply, timedOut, err := r.wait("plan", why+"\nWrite one: pw plan submit "+r.id+" <file>", MsgPlan, 7*24*time.Hour, "fail")
		if err != nil || timedOut || strings.TrimSpace(reply) == "stop" {
			return nil, err
		}
		p, err := r.check(fmt.Sprintf("plan-parse:%d", i), func() (*plan.Doc, error) { return plan.Parse([]byte(reply), r.cfg) })
		if err != nil || p.Err == "" {
			return p.Doc, err
		}
		why = p.Err
	}
	return nil, nil
}

// check runs a plan check that reads town.yaml as a saved step: a replay gets the same outcome
// and the same plan (the checks fill defaults) whatever town.yaml says by then.
func (r *inv) check(name string, f func() (*plan.Doc, error)) (checked, error) {
	return dbos.RunAsStep(r.ctx, func(context.Context) (checked, error) {
		d, err := f()
		if err != nil {
			return checked{Err: err.Error()}, nil
		}
		return checked{Doc: d}, nil
	}, dbos.WithStepName(name))
}

// name is <domain>-<goal> for an agent step the plan did not name. The domain is the watch that
// opened the Thread, else the first system the Thread is about, else the first connection the step
// uses. The goal is the finding's key for a watch's responder, the step id when it is a word, else
// the first words of the prompt.
func (r *inv) name(id, prompt string, uses []string) string {
	domain, goal := r.watch, id
	for _, n := range r.brief.Nodes {
		if s, ok := strings.CutPrefix(n, "system/"); ok && domain == "" {
			domain = s
		}
	}
	if domain == "" {
		domain = cmp.Or(strings.Join(uses[:min(len(uses), 1)], ""), "town")
	}
	switch {
	case r.watch != "" && id == "respond":
		goal = r.brief.Key
	case len(id) < 3:
		goal = strings.Join(strings.Fields(prompt)[:min(len(strings.Fields(prompt)), 5)], " ")
	}
	return plan.AgentName(domain, goal)
}

// mayorTurn runs one Mayor turn (plan or judge) with one retry, each attempt the unit judge; nil
// means both attempts failed or gave no turn, or a gate stopped it (r.halt).
func (r *inv) mayorTurn(prompt string, round int) (*plan.Turn, error) {
	for range 2 {
		var t *plan.Turn
		err := r.unit(Unit{Name: UnitJudge, Gated: true}, func(rec *Rec) error {
			r.turns++
			task := fmt.Sprintf("%s.mayor.%d", r.id, r.turns)
			h, err := r.startStep(task, StepIn{Task: task, Kind: "mayor", Prompt: prompt, Profile: "mayor",
				Settings: r.c.capped(r.c.Town.AgentSettings("mayor"))}, QueueStaff, "mayor", 1, r.name(fmt.Sprintf("mayor-turn-%d", r.turns), "", nil))
			if err != nil {
				return err
			}
			out, err := r.agent(task, "mayor", "mayor", "", h, 1, round, true)
			if err != nil {
				return err
			}
			var turn plan.Turn
			rec.Labels["turn"], rec.Labels["outcome"], rec.Labels["playbook"] = map[bool]string{true: "plan", false: "judge"}[round == 0], "no-turn", r.playbook()
			rec.Measures["round"] = float64(round)
			if out.Outcome == "result" && json.Unmarshal(out.Result, &turn) == nil {
				t, rec.Labels["outcome"] = &turn, verdictLabel(cmp.Or(turn.Verdict, "plan"))
			}
			return nil
		})
		if err != nil || r.halt != "" || t != nil {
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
