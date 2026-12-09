package api

// The Investigations tab: every open investigation and the last ten
// ended, with their steps and which one runs now. Read from the tables the work log reads
// (investigations, plans, tasks, tool_calls, inbox, usage).

import (
	"context"
	"encoding/json"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/asitha-w/pw-town/internal/api/client"
	"github.com/asitha-w/pw-town/internal/inbox"
	"github.com/asitha-w/pw-town/internal/plan"
	"github.com/asitha-w/pw-town/internal/runes"
)

func (s *Server) investigations(ctx context.Context) ([]client.InvRow, error) {
	type row struct {
		client.InvRow
		Plan json.RawMessage
		More bool
	}
	rows, err := s.Pool.Query(ctx, `select i.id, i.thread_id, t.title, i.goal, i.started_by, coalesce(i.route, ''),
		coalesce(i.outcome, ''), coalesce(i.answer, ''), i.rounds, i.created_at, i.closed_at,
		coalesce((select sum(cost_usd) from town.usage u where u.investigation = i.id), 0)::float8,
		coalesce((select array_agg(b.id || ' ' || b.kind order by b.created_at) from town.inbox b where b.state = 'open'
			and b.addressee in ('session', 'overseer') and (b.subject = 'inv:' || i.id or b.subject like 'task:' || i.id || '.%')), '{}'),
		coalesce((select body from town.plans p where p.investigation = i.id order by version desc limit 1), '{}'),
		exists (select 1 from town.inbox b where b.message = 'plan' and b.state = 'open' and b.subject = 'inv:' || i.id
			and b.body like $1 || '%'),
		coalesce((select short from town.short_ids s where s.kind = 'investigation' and s.ref = i.id), '')
		from town.investigations i join town.threads t on t.id = i.thread_id
		where i.outcome is null or i.id in (select id from town.investigations where outcome is not null order by closed_at desc limit 10)
		order by i.created_at desc limit 100`, inbox.PlanMore)
	if err != nil {
		return nil, err
	}
	var all []row
	var ids []string
	for rows.Next() {
		var r row
		x := &r.InvRow
		if err := rows.Scan(&x.ID, &x.Thread, &x.ThreadTitle, &x.Goal, &x.StartedBy, &x.Route, &x.Outcome, &x.Answer, &x.Round,
			&x.Created, &x.Closed, &x.CostUSD, &x.Waiting, &r.Plan, &r.More, &x.Short); err != nil {
			rows.Close()
			return nil, err
		}
		all, ids = append(all, r), append(ids, x.ID)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}
	steps, err := s.stepStates(ctx, ids)
	if err != nil {
		return nil, err
	}
	results, err := s.stepResults(ctx, ids)
	if err != nil {
		return nil, err
	}
	mayor, err := s.mayorTurns(ctx, ids)
	if err != nil {
		return nil, err
	}
	out := []client.InvRow{}
	for _, r := range all {
		x := r.InvRow
		if s.Town != nil {
			x.MaxRounds, x.LimitUSD = s.Town.Limits.MaxRounds, s.Town.Limits.InvestigationUSD
		}
		x.Group = "running"
		switch {
		case x.Outcome != "":
			x.Group = "ended"
		case len(x.Waiting) > 0:
			x.Group = "waiting"
		}
		var d plan.Doc
		json.Unmarshal(r.Plan, &d)
		x.Steps = []client.InvStep{}
		for _, st := range d.Steps {
			key := x.ID + " " + st.ID
			if st.Do == plan.DoAsk {
				key = x.ID + " ask:" + runes.Cut(st.Question, 4000, "…")
			}
			got, ok := steps[key]
			switch {
			case ok:
			case x.Outcome != "":
				got.State = "skipped" // never ran: a skip rule, or the investigation ended first
			default:
				got.State = "pending"
			}
			got.ID, got.Name, got.Do, got.Task, got.Result = st.ID, st.Name, st.Do, stepText(st), results[x.ID+" "+st.ID]
			x.Steps = append(x.Steps, got)
		}
		x.Steps = withMayor(x.Steps, mayor[x.ID])
		current := false
		for i := range x.Steps {
			st := &x.Steps[i]
			st.Current = x.Outcome == "" && (st.State == "running" || st.State == "queued" || st.State == "parked")
			current = current || st.Current
		}
		for i := range x.Steps { // between steps: the next to run
			if !current && x.Outcome == "" && x.Steps[i].State == "pending" {
				x.Steps[i].Current, current = true, true
			}
		}
		if r.More {
			x.Proposed, x.ProposedWhy = s.proposed(ctx, x.ID)
		}
		out = append(out, x)
	}
	return out, nil
}

// stepStates is the state of every step of the investigations ids, keyed "<inv> <step>" (an ask
// step "<inv> ask:<question>"): an open approval or question first, then an ended call, a call in
// flight (DBOS), and the newest task row of an agent step or a Mayor turn.
func (s *Server) stepStates(ctx context.Context, ids []string) (map[string]client.InvStep, error) {
	rows, err := s.Pool.Query(ctx, `select inv, step, state, since, text, note, ended, role, finding, usd, model from (
		select substr(b.subject, 5) inv, 'ask:' || b.body step, case b.state when 'open' then 'parked' when 'replied' then 'done' else 'failed' end state,
			b.created_at since, '' text, b.id note, 0 prio, null::timestamptz ended, '' role, '' finding, 0::float8 usd, '' model
			from town.inbox b where b.message like 'reply:%' and b.subject = any(select 'inv:' || x from unnest($1::text[]) x)
		union all select * from (select distinct on (t.investigation, t.step) t.investigation, t.step,
			case when t.state = 'running' and t.token_hash = '' then 'queued' else t.state end, t.started_at,
			coalesce(t.progress->>'last', ''), coalesce(t.fail_reason, ''), 3, `+taskFacts+` from town.tasks t
			where t.kind = 'step' and t.step <> 'mayor' and t.investigation = any($1) order by t.investigation, t.step, t.started_at desc) t) x order by prio`, ids)
	if err != nil {
		return nil, err
	}
	out := map[string]client.InvStep{}
	var inv, step string
	var st client.InvStep
	var since time.Time
	var ended *time.Time
	_, err = pgx.ForEachRow(rows, []any{&inv, &step, &st.State, &since, &st.Text, &st.Note, &ended, &st.Role, &st.Finding, &st.CostUSD, &st.Model}, func() error {
		if _, seen := out[inv+" "+step]; !seen {
			st.Since, st.Text, st.Ended = since, runes.Cut(st.Text, 80, "…"), time.Time{}
			if ended != nil {
				st.Ended = *ended
			}
			out[inv+" "+step] = st
		}
		return nil
	})
	return out, err
}

// taskFacts are the columns of a task t the page shows beside its state: when it ended, its role,
// its result's one line, what it cost and the model it ran on.
const taskFacts = `t.ended_at, coalesce(t.profile, ''), left(coalesce(t.result->>'finding', t.result->>'answer', ''), 300),
	coalesce((select sum(u.cost_usd) from town.usage u where u.ref = t.id), 0)::float8,
	coalesce((select max(u.model) from town.usage u where u.ref = t.id), '')`

// mayorTurns is every Mayor turn of the investigations ids, oldest first, keyed by investigation.
func (s *Server) mayorTurns(ctx context.Context, ids []string) (map[string][]client.InvStep, error) {
	rows, err := s.Pool.Query(ctx, `select t.investigation, case when t.state = 'running' and t.token_hash = '' then 'queued' else t.state end,
		t.started_at, coalesce(t.fail_reason, ''), coalesce(jsonb_pretty(t.result), ''), `+taskFacts+` from town.tasks t
		where t.kind = 'step' and t.step = 'mayor' and t.investigation = any($1) order by t.started_at`, ids)
	if err != nil {
		return nil, err
	}
	out := map[string][]client.InvStep{}
	var inv string
	var ended *time.Time
	st := client.InvStep{ID: "mayor", Do: "mayor"}
	_, err = pgx.ForEachRow(rows, []any{&inv, &st.State, &st.Since, &st.Note, &st.Result, &ended, &st.Role, &st.Finding, &st.CostUSD, &st.Model}, func() error {
		st.Ended, st.Result = time.Time{}, runes.Cut(st.Result, resultCap, "\n… (cut; the whole of it: pw work log "+inv+")")
		if ended != nil {
			st.Ended = *ended
		}
		out[inv] = append(out[inv], st)
		return nil
	})
	return out, err
}

// withMayor puts the Mayor's turns among the plan's steps in the order they ran: a turn that
// started before the first step plans the work, a later one judges the results.
func withMayor(steps, turns []client.InvStep) []client.InvStep {
	var first time.Time
	for _, st := range steps {
		if !st.Since.IsZero() && (first.IsZero() || st.Since.Before(first)) {
			first = st.Since
		}
	}
	out := []client.InvStep{}
	var after []client.InvStep
	for _, m := range turns {
		if first.IsZero() || m.Since.Before(first) {
			m.Name = "plans the work"
			out = append(out, m)
		} else {
			m.Name = "judges the results"
			after = append(after, m)
		}
	}
	return append(append(out, steps...), after...)
}

// resultCap is the most characters of one step's result the page carries.
const resultCap = 8000

// stepResults is what each step of the investigations ids gave back, raw, keyed "<inv> <step>":
// an agent step's or Mayor turn's latest result.
func (s *Server) stepResults(ctx context.Context, ids []string) (map[string]string, error) {
	rows, err := s.Pool.Query(ctx, `select inv, step, text from (
		select distinct on (t.investigation, t.step) t.investigation inv, t.step, jsonb_pretty(t.result) text
			from town.tasks t where t.kind = 'step' and t.result is not null and t.investigation = any($1)
			order by t.investigation, t.step, t.started_at desc) a`, ids)
	if err != nil {
		return nil, err
	}
	out := map[string]string{}
	var inv, step, text string
	_, err = pgx.ForEachRow(rows, []any{&inv, &step, &text}, func() error {
		out[inv+" "+step] = runes.Cut(text, resultCap, "\n… (cut; the whole of it: pw work log "+inv+")")
		return nil
	})
	return out, err
}
