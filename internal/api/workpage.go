package api

// One Work, live or finished (GET /v1/work/{id}: the page's Work page and pw show): its
// row while it lives; its record of kind work and its knowledge node once it ended; its runs from
// DBOS (ListWorkflows by parent) with what each was given, found and did, while DBOS keeps them;
// their costs and tool calls from town.record; and its story in order.

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/dbos-inc/dbos-transact-golang/dbos"

	"github.com/asitha-w/pw-town/internal/api/client"
	"github.com/asitha-w/pw-town/internal/flow"
	"github.com/asitha-w/pw-town/internal/know"
	"github.com/asitha-w/pw-town/internal/runes"
)

var errNoWork = errors.New("no such Work")

func (s *Server) workGet(w http.ResponseWriter, r *http.Request) {
	p, err := s.WorkPage(r.Context(), r.PathValue("id"))
	switch {
	case errors.Is(err, errNoWork):
		fail(w, http.StatusNotFound, "no Work "+r.PathValue("id"))
	case err != nil:
		fail(w, http.StatusInternalServerError, err.Error())
	default:
		s.reply(w, r, http.StatusOK, p)
	}
}

// workOf is the workflow id of a Work named by its id (work-7), its workflow id, its record
// (record-812) or, once its id is pruned, a line on its node (work/work-7, or -2, ... when that name
// was taken) keyed by a Work this town has a record of, never a carried node's Work.
func (s *Server) workOf(ctx context.Context, id string) string {
	id = strings.ToLower(strings.TrimPrefix(id, "work/"))
	var ref string
	s.Pool.QueryRow(ctx, `select coalesce(
		(select ref from town.enums where set = 'id' and value = $1),
		(select work from town.record where kind = $2 and 'record-' || id = $1),
		(select id from town.work where id = $1),
		(select work from town.record where kind = $2 and work = $1),
		(select split_part(e.key, ':', 2) from knowledge.entries e, generate_series(1, 99) i where e.node_id = 'work/' || $1 ||
			case when i > 1 then '-' || i else '' end and e.key like 'work:%' and exists (select 1 from town.record r
			where r.kind = $2 and r.work = split_part(e.key, ':', 2)) order by i limit 1), '')`,
		id, flow.RecordWork).Scan(&ref)
	return ref
}

// WorkPage reads one Work, live or finished.
func (s *Server) WorkPage(ctx context.Context, id string) (client.WorkPage, error) {
	p := client.WorkPage{Kept: s.keptDays(), Runs: []client.RunRow{}, Story: []client.StoryLine{}}
	ref := s.workOf(ctx, id)
	if ref == "" {
		return p, errNoWork
	}
	items, err := s.items(ctx, s.Core.Waits.Of(ref))
	if err != nil {
		return p, err
	}
	ws, err := s.works(ctx, ref, items)
	if err != nil {
		return p, err
	}
	fs, err := s.finished(ctx, ref, 1)
	if err != nil {
		return p, err
	}
	if len(ws) == 1 {
		p.Work, p.Live = ws[0], true
	}
	if len(fs) == 1 {
		p.Record = &fs[0]
		p.Work.Ref, p.Work.ID, p.Work.Key, p.Work.Source, p.Work.Watch = ref, fs[0].ID, fs[0].Key, fs[0].Source, fs[0].Watch
		p.Work.Title, p.Work.SpentUSD = fs[0].Title, fs[0].CostUSD
	}
	if !p.Live && p.Record == nil {
		return p, errNoWork
	}
	if p.Work.ID == "" && strings.HasPrefix(strings.ToLower(id), "work-") {
		p.Work.ID = strings.ToLower(id)
	}
	if p.Work.ID != "" {
		n, _ := flow.WorkNode(ctx, s.Pool, ref, p.Work.ID) // "" is no node: Describe finds none
		if d, err := know.Describe(ctx, s.Pool, n); err == nil {
			p.Node, p.NodeText = d.Node.ID, masked(d.Text)
			p.Work.Title = cmp.Or(p.Work.Title, d.Node.Title)
		}
	}
	var steps []dbos.StepInfo
	if d := s.dbosCtx(); d != nil {
		own, err := dbos.ListWorkflows(d, dbos.WithFilterWorkflowIDs(ref), dbos.WithFilterLoadOutput(false))
		if err != nil {
			return p, err
		}
		p.Pruned = len(own) == 0
		if len(own) == 1 && !p.Live {
			var in flow.WorkIn
			listed(own[0].Input, &in)
			p.Work.Title, p.Work.Goal, p.Work.StartedAt = cmp.Or(p.Work.Title, in.Title), masked(in.Goal), own[0].CreatedAt
		}
		if len(own) == 1 {
			if steps, err = dbos.GetWorkflowSteps(d, ref); err != nil {
				return p, err
			}
		}
		if p.Runs, err = s.runs(ctx, ref, p.Work.Runs); err != nil {
			return p, err
		}
	}
	if p.Calls, err = s.callRows(ctx, "work = $2", ref, 500); err != nil {
		return p, err
	}
	slices.Reverse(p.Calls)
	p.Story, err = s.story(ctx, p, steps)
	return p, err
}

// listed reads a value DBOS listed (a JSON text, or a decoded value) into out.
func listed(v any, out any) {
	b, _ := json.Marshal(v)
	if s, ok := v.(string); ok {
		b = []byte(s)
	}
	json.Unmarshal(b, out)
}

// runs are a Work's runs from DBOS, oldest first, each with what it was given and found, its steps,
// its cost and tool calls, and, while it runs, its progress (live).
func (s *Server) runs(ctx context.Context, ref string, live []client.RunRow) ([]client.RunRow, error) {
	d := s.dbosCtx()
	ws, err := dbos.ListWorkflows(d, dbos.WithFilterParentWorkflowID(ref))
	if err != nil {
		return nil, err
	}
	slices.SortFunc(ws, func(a, b dbos.WorkflowStatus) int { return a.CreatedAt.Compare(b.CreatedAt) })
	out := []client.RunRow{}
	for _, w := range ws {
		str := func(k string) string { v, _ := w.Attributes[k].(string); return v }
		r := client.RunRow{Ref: w.ID, ID: str("run"), Step: str("step"), Name: str("name"), Profile: str("profile"), Kind: "worker",
			Runner: w.ExecutorID, Started: w.CreatedAt, Ended: w.CompletedAt, Given: givenOf(w)}
		if r.Step == "mayor" {
			r.Kind = "mayor"
		}
		r.Status = map[dbos.WorkflowStatusType]string{dbos.WorkflowStatusPending: "running", dbos.WorkflowStatusSuccess: "done",
			dbos.WorkflowStatusCancelled: "cancelled", dbos.WorkflowStatusEnqueued: "queued"}[w.Status]
		if r.Status == "" {
			r.Status = "failed"
		}
		var o flow.StepOut
		listed(w.Output, &o)
		r.Outcome, r.Found = o.Outcome, found(o)
		if w.Error != nil {
			r.Found = masked(runes.Cut(w.Error.Error(), 300, "…"))
		}
		if i := slices.IndexFunc(live, func(l client.RunRow) bool { return l.Ref == w.ID }); i >= 0 {
			r.Turns, r.Last, r.Quiet = live[i].Turns, live[i].Last, live[i].Quiet
		}
		steps, err := dbos.GetWorkflowSteps(d, w.ID, dbos.WithStepsLoadOutput(false))
		if err != nil {
			return nil, err
		}
		for _, st := range steps {
			x := client.RunStep{ID: st.StepID, Name: st.StepName, Start: st.StartedAt}
			if !st.CompletedAt.IsZero() {
				x.Ms = st.CompletedAt.Sub(st.StartedAt).Milliseconds()
			}
			if st.Error != nil {
				x.Error = masked(runes.Cut(st.Error.Error(), 200, "…"))
			}
			r.Steps = append(r.Steps, x)
		}
		s.Pool.QueryRow(ctx, `select coalesce((measures->>'cost_usd')::float8, 0) from town.record where kind = $1 and run = $2`,
			flow.RecordCost, w.ID).Scan(&r.CostUSD)
		if r.Calls, err = s.callRows(ctx, "run = $2", w.ID, 500); err != nil {
			return nil, err
		}
		slices.Reverse(r.Calls)
		out = append(out, r)
	}
	return out, nil
}

// callRows are calls through the door from their records, newest first, at most limit: those whose
// record r meets cond, a condition on its one argument $2. A call still waiting for the runner that
// holds its connection says which runner and when it was last seen.
func (s *Server) callRows(ctx context.Context, cond string, arg any, limit int) ([]client.CallRow, error) {
	cs, err := collect[client.CallRow](ctx, s, `select 'record-' || id, at, coalesce(body->>'tool', ''),
		concat_ws(' ', body->>'tool', (select string_agg(a, ' ') from jsonb_array_elements_text(body->'argv') a)),
		coalesce(labels->>'connection', ''), coalesce((body->>'exit_code')::int, 0), left(concat_ws(E'\n', body->>'stdout', body->>'stderr'), 2000),
		coalesce(town.id_of('work', work), ''), coalesce(work, ''), coalesce(town.id_of('run', run), ''), name, coalesce(labels->>'state', ''),
		coalesce(labels->>'change', ''), coalesce(labels->>'needs', ''), coalesce(labels->>'level', ''), coalesce(labels->>'leave', ''),
		coalesce(labels->>'runner', ''), coalesce(body->>'rule', ''), coalesce(body->>'reason', ''),
		coalesce((select 'waiting for runner ' || h.runner || coalesce(', last seen ' || to_char(n.seen at time zone 'UTC', 'YYYY-MM-DD HH24:MI:SS"Z"'), ', never seen')
			from town.handoffs h left join town.runners n on n.name = h.runner where h.id = r.labels->>'call' || '.command' and h.state = 'queued'), '')
		from town.record r where kind = $1 and `+cond+` order by at desc, id desc limit $3`, flow.RecordCall, arg, limit)
	for i := range cs {
		c := &cs[i]
		c.Command, c.Output, c.Reason, c.Rule = masked(c.Command), masked(c.Output), masked(c.Reason), masked(c.Rule)
	}
	return cs, err
}

// Calls is the page's Calls tab: the last calls through the door, newest first.
func (s *Server) Calls(ctx context.Context) ([]client.CallRow, error) {
	return s.callRows(ctx, "$2 = ''", "", 200)
}

// found is what a run came back with, in a line: a worker's finding, a Mayor's verdict, a question
// or why it failed; masked.
func found(o flow.StepOut) string {
	var res struct{ Finding, Verdict, Answer, Question string }
	json.Unmarshal(o.Result, &res)
	t := cmp.Or(res.Finding, res.Answer, res.Question, o.Question, o.Reason)
	if t == "" && res.Verdict != "" {
		t = "verdict " + res.Verdict
	}
	if t == "" && len(o.Result) > 0 {
		t = string(o.Result)
	}
	return masked(runes.Cut(t, 600, "…"))
}

// story is what happened to a Work, in order: its start, its units (town.record), what it asked
// and the replies (its DBOS steps, while DBOS keeps them), what the overseer said, and its end.
func (s *Server) story(ctx context.Context, p client.WorkPage, steps []dbos.StepInfo) ([]client.StoryLine, error) {
	var out []client.StoryLine
	add := func(at time.Time, what, ref, text string, usd float64) {
		out = append(out, client.StoryLine{At: at, What: what, Ref: ref, Text: masked(runes.Cut(text, 600, "…")), USD: usd})
	}
	start := p.Work.StartedAt
	if len(steps) > 0 && (start.IsZero() || steps[0].StartedAt.Before(start)) {
		start = steps[0].StartedAt
	}
	add(start, "start", p.Work.ID, strings.TrimSpace(p.Work.Source+" "+p.Work.Key+": "+p.Work.Title), 0)
	type unit struct {
		At                                         time.Time
		Name, Outcome, Step, Profile, Role, Reason string
		Steps                                      int
		USD                                        float64
	}
	units, err := collect[unit](ctx, s, `select at, name, coalesce(labels->>'outcome', ''), coalesce(labels->>'step', ''), coalesce(labels->>'profile', ''),
		coalesce(labels->>'role', ''), coalesce(labels->>'reason', ''), coalesce((measures->>'steps')::int, 0), coalesce((measures->>'cost_usd')::float8, 0)
		from town.record where kind = 'unit' and work = $1 order by at, id`, p.Work.Ref)
	if err != nil {
		return nil, err
	}
	for _, u := range units {
		text := u.Outcome
		switch {
		case u.Name == flow.UnitAgent && u.Role == "mayor", u.Name == flow.UnitKnow, u.Name == flow.UnitLearn, u.Name == flow.UnitAnswer && p.Record != nil, u.Name == flow.UnitAsk && len(steps) > 0:
			continue // the judge's line, and the record's, say it
		case u.Name == flow.UnitAgent:
			text = "step " + u.Step + " (" + u.Profile + "): " + u.Outcome
		case u.Name == flow.UnitJudge:
			text = "the Mayor: " + u.Outcome
		case u.Name == flow.UnitRounds:
			text = "a round of " + itoa(u.Steps) + " steps"
		}
		if u.Reason != "" {
			text += " (" + u.Reason + ")"
		}
		add(u.At, u.Name, "", text, u.USD)
	}
	if len(p.Work.Plan) > 0 {
		var b strings.Builder
		for _, st := range p.Work.Plan {
			b.WriteString(st.ID + " " + st.Do + " " + cmp.Or(st.Name, st.Role) + "; ")
		}
		at := start
		if i := slices.IndexFunc(units, func(u unit) bool { return u.Name == flow.UnitJudge }); i >= 0 {
			at = units[i].At
		}
		add(at.Add(time.Millisecond), "plan", "", strings.TrimSuffix(b.String(), "; "), 0)
	}
	for _, st := range steps {
		switch st.StepName {
		case "wait-open":
			var w client.Wait
			listed(st.Output, &w)
			q := w.Question
			if len(w.Options) > 0 {
				q += " [" + strings.Join(w.Options, " | ") + "]"
			}
			add(st.StartedAt, "asked", w.Item, q, 0)
		case "DBOS.recv":
			var r flow.Reply
			listed(st.Output, &r)
			if r.From == flow.FromOverseer {
				add(st.CompletedAt, "replied", "", r.Text, 0)
			}
		}
	}
	ms, err := s.misses(ctx, p.Work.Ref)
	for _, m := range ms {
		add(m.At, "miss", "", m.Name+" against "+m.Playbook+" version "+m.Version, 0)
	}
	for _, sd := range p.Work.Said {
		add(sd.At, "said", "", sd.Text, 0)
	}
	if r := p.Record; r != nil {
		add(r.At, "finished", r.Record, strings.TrimSpace(r.Outcome+" "+r.Reason)+" after "+itoa(r.Rounds)+" rounds", r.CostUSD)
	}
	slices.SortStableFunc(out, func(a, b client.StoryLine) int { return a.At.Compare(b.At) })
	return out, err
}

func itoa(n int) string { b, _ := json.Marshal(n); return string(b) }

// watchRuns is GET /v1/defs/watch/{name}/runs (pw show <watch>): a watch's runs, newest first, from
// its records of kind watch; what the script printed is masked.
func (s *Server) watchRuns(w http.ResponseWriter, r *http.Request) {
	rs, err := collect[client.WatchRun](r.Context(), s, `select 'record-' || id, coalesce(run, ''), coalesce(labels->>'run', ''), at,
		coalesce((labels->>'version')::int, 0), coalesce(labels->>'outcome', ''), coalesce((measures->>'findings')::int, 0),
		coalesce((measures->>'opened')::int, 0), coalesce((measures->>'resolved')::int, 0), coalesce(body->>'error', ''), coalesce(body->>'output', '')
		from town.record where kind = $1 and name = $2 order by at desc, id desc limit 50`, flow.RecordWatch, r.PathValue("name"))
	if err != nil {
		fail(w, http.StatusInternalServerError, err.Error())
		return
	}
	for i := range rs {
		rs[i].Error, rs[i].Output = masked(rs[i].Error), masked(rs[i].Output)
	}
	s.reply(w, r, http.StatusOK, rs)
}

// Definitions is the Definitions tab: every version of each watch and job, newest first, with its
// trial (a watch) and the item its proposal waits on.
func (s *Server) Definitions(ctx context.Context) ([]client.DefRow, error) {
	ds, err := collect[client.DefRow](ctx, s, `select coalesce(town.id_of(kind, name), ''), kind, name, version, state, by, at, body,
		coalesce((select concat_ws(' · ', r.labels->>'outcome', (r.measures->>'findings') || ' findings', r.body->>'error', to_char(r.at, 'YYYY-MM-DD HH24:MI'))
			from town.record r where r.kind = 'watch' and r.name = d.name and r.labels->>'run' = 'trial' and r.labels->>'version' = d.version::text
			order by r.id desc limit 1), ''), null
		from town.defs d where kind in ('watch', 'job') order by kind desc, name, version desc`)
	if err != nil {
		return nil, err
	}
	items, err := s.items(ctx, s.Core.Waits.List())
	for i := range ds {
		ds[i].Trial = masked(ds[i].Trial)
		for _, it := range items {
			if it.Work == "proposal:"+ds[i].Kind+"/"+ds[i].Name+"@"+itoa(ds[i].Version) {
				ds[i].Proposal = &it
			}
		}
	}
	return ds, err
}
