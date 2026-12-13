package api

// The Town Hall: what needs the overseer and what runs now, for the page and pw now
// (GET /v1/townhall). The inbox is the core's cache of open waits; the Works are their rows; the
// schedules are town.defs and town.record; nothing here reads a DBOS table.

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/dbos-inc/dbos-transact-golang/dbos"

	"github.com/asitha-w/pw-town/internal/api/client"
	"github.com/asitha-w/pw-town/internal/flow"
	"github.com/asitha-w/pw-town/internal/plan"
	"github.com/asitha-w/pw-town/internal/runes"
	"github.com/asitha-w/pw-town/internal/town"
	"github.com/asitha-w/pw-town/internal/watch"
)

// hallCache keeps the snapshot this long, unless a change notice came since (hall.stale).
const hallCache = time.Second

// snap is the snapshot's cache.
type snap struct {
	mu    sync.Mutex
	at    time.Time
	hall  client.Hall
	stale atomic.Bool
}

func (s *Server) townhall(w http.ResponseWriter, r *http.Request) {
	h, err := s.Hall(r.Context())
	if err != nil {
		fail(w, http.StatusInternalServerError, err.Error())
		return
	}
	s.reply(w, r, http.StatusOK, h)
}

// Hall is the snapshot, built at most once a second.
func (s *Server) Hall(ctx context.Context) (client.Hall, error) {
	c := &s.snap
	c.mu.Lock()
	defer c.mu.Unlock()
	if !c.stale.Swap(false) && time.Since(c.at) < hallCache {
		return c.hall, nil
	}
	ctx, cancel := context.WithTimeout(ctx, 8*time.Second)
	defer cancel()
	h, err := s.buildHall(ctx)
	if err == nil {
		c.hall, c.at = h, time.Now()
	}
	return h, err
}

func (s *Server) buildHall(ctx context.Context) (h client.Hall, err error) {
	h.At, h.Kept = time.Now().UTC(), s.keptDays()
	q := func(part string, f func() error) {
		if e := f(); e != nil && err == nil {
			err = fmt.Errorf("%s: %w", part, e)
		}
	}
	q("inbox", func() (e error) { h.Inbox, e = s.items(ctx, s.Core.Waits.List()); return })
	for _, p := range s.Problems(ctx) {
		since, _ := time.Parse(time.RFC3339, p.Since)
		h.Problems = append(h.Problems, client.Problem{ID: p.ID, Subject: p.Subject, Severity: p.Severity, Title: p.Title,
			Evidence: masked(p.Evidence), Fix: p.Fix, Since: since})
	}
	q("works", func() (e error) { h.Works, e = s.works(ctx, "", h.Inbox); return })
	q("schedules", func() (e error) { h.Schedules, e = s.schedules(ctx); return })
	q("finished", func() (e error) { h.Finished, e = s.finished(ctx, "", 20); return })
	q("settled", func() (e error) {
		h.Settled, e = collect[client.Settled](ctx, s, `select key, watch, coalesce(town.id_of('work', work), ''), work, answer, at, seen_at, seen
			from town.settled order by at desc limit 200`)
		for i := range h.Settled {
			h.Settled[i].Answer = masked(h.Settled[i].Answer)
		}
		return
	})
	q("town", func() (e error) { h.Town, e = s.townLine(ctx, h); return })
	q("residents", func() (e error) { h.Residents, e = s.residents(ctx, h); return })
	return h, err
}

// items are open waits as the inbox shows them: what waits, its title, and the commands that answer.
func (s *Server) items(ctx context.Context, ws []client.Wait) ([]client.Item, error) {
	type row struct{ ID, Short, Title string }
	rows, err := collect[row](ctx, s, `select id, coalesce(town.id_of('work', id), ''), title from town.work`)
	if err != nil {
		return nil, err
	}
	out := []client.Item{}
	for _, w := range ws {
		w.Question = masked(w.Question)
		it := client.Item{Wait: w, WorkID: w.Work}
		if def, ok := strings.CutPrefix(w.Work, "proposal:"); ok {
			it.WorkID, it.Title = "proposal", "approve "+def
		} else if i := slices.IndexFunc(rows, func(r row) bool { return r.ID == w.Work }); i >= 0 {
			it.WorkID, it.Title = rows[i].Short, rows[i].Title
		}
		for _, o := range w.Options {
			it.Replies = append(it.Replies, "pw reply "+w.Item+" "+o)
		}
		if len(w.Options) == 0 {
			it.Replies = []string{"pw reply " + w.Item + ` "<your answer>"`}
		}
		out = append(out, it)
	}
	return out, nil
}

// rowState is what a Work's row keeps in state, as flow writes it.
type rowState struct {
	Phase  string           `json:"phase"`
	Goal   string           `json:"goal"`
	Plan   *plan.Doc        `json:"plan"`
	Round  int              `json:"round"`
	Answer string           `json:"answer"`
	By     string           `json:"by"`
	Later  string           `json:"later"`
	News   *client.WorkNews `json:"news"`
	Follow *client.Follow   `json:"follow"`
	Back   string           `json:"came_back"`
	Said   []client.Said    `json:"said"`
}

// progress is one run on a Work's row while it runs: from its start, then the runner's posts.
type progress struct {
	Run     string    `json:"run"`
	Name    string    `json:"name"`
	Profile string    `json:"profile"`
	At      time.Time `json:"at"`
	Turns   int       `json:"turns"`
	Cost    float64   `json:"cost_usd"`
	Last    string    `json:"last"`
	Done    bool      `json:"done"`
}

// quietAfter: a running run whose last progress is older is marked quiet.
const quietAfter = 2 * time.Minute

// works are the live Works (only the one whose workflow id is ref, when set), newest first, each
// with its state, spend, waits among items and running runs.
func (s *Server) works(ctx context.Context, ref string, items []client.Item) ([]client.WorkRow, error) {
	rows, err := s.Pool.Query(ctx, `select id, coalesce(town.id_of('work', id), ''), key, title, theme, source, coalesce(watch, ''), state, progress,
		started_at, (select coalesce(sum((r.measures->>'cost_usd')::float8), 0) from town.record r where r.kind = $2 and r.work = w.id)
		from town.work w where $1 = '' or id = $1 order by started_at desc`, ref, flow.RecordCost)
	if err != nil {
		return nil, err
	}
	out := []client.WorkRow{}
	var ids []string
	for rows.Next() {
		var x client.WorkRow
		var st rowState
		var stj, pj []byte
		var prog map[string]progress
		if err := rows.Scan(&x.Ref, &x.ID, &x.Key, &x.Title, &x.Theme, &x.Source, &x.Watch, &stj, &pj, &x.StartedAt, &x.SpentUSD); err != nil {
			rows.Close()
			return nil, err
		}
		json.Unmarshal(stj, &st)
		json.Unmarshal(pj, &prog)
		x.Phase, x.Round, x.Goal, x.Answer, x.By, x.Later, x.News, x.Said = st.Phase, st.Round, st.Goal, masked(st.Answer), st.By, st.Later, st.News, st.Said
		x.Follow, x.CameBack = st.Follow, st.Back
		if st.Plan != nil {
			for _, p := range st.Plan.Steps {
				x.Plan = append(x.Plan, client.PlanStep{ID: p.ID, Name: p.Name, Do: p.Do, Role: p.Role, Text: masked(cmp.Or(p.Prompt, p.Question))})
			}
		}
		for _, it := range items {
			if it.Work == x.Ref {
				x.Waits = append(x.Waits, it)
			}
		}
		for wf, p := range prog {
			r := client.RunRow{ID: p.Run, Ref: wf, Name: p.Name, Profile: p.Profile, Status: "queued", Started: p.At, Turns: p.Turns,
				CostUSD: p.Cost, Last: masked(runes.Cut(p.Last, 120, "…")), Kind: "worker"}
			if p.Done {
				r.Status = "ending"
			}
			x.Runs = append(x.Runs, r)
			ids = append(ids, wf)
		}
		slices.SortFunc(x.Runs, func(a, b client.RunRow) int { return a.Started.Compare(b.Started) })
		out = append(out, x)
	}
	rows.Close()
	if err := rows.Err(); err != nil || len(ids) == 0 || s.dbosCtx() == nil {
		return out, err
	}
	// what DBOS says of each: queued or running, and on which runner
	ws, err := dbos.ListWorkflows(s.dbosCtx(), dbos.WithFilterWorkflowIDs(ids...), dbos.WithFilterLoadInput(false), dbos.WithFilterLoadOutput(false))
	by := map[string]dbos.WorkflowStatus{}
	for _, w := range ws {
		by[w.ID] = w
	}
	for i := range out {
		for j := range out[i].Runs {
			r := &out[i].Runs[j]
			w, ok := by[r.Ref]
			if !ok {
				continue
			}
			r.Step, _ = w.Attributes["step"].(string)
			if r.Step == "mayor" {
				r.Kind = "mayor"
			}
			if w.Status == dbos.WorkflowStatusPending && r.Status != "ending" {
				r.Status, r.Runner = "running", w.ExecutorID
				r.Quiet = time.Since(r.Started) > quietAfter && r.Last == ""
			}
		}
	}
	return out, err
}

// schedules are the watches and jobs that are active or paused, and upkeep: each one's state,
// last run and error, next tick, backoff and live Works, and the commands that steer it.
func (s *Server) schedules(ctx context.Context) ([]client.Schedule, error) {
	type row struct {
		Kind, Name, Body, State, ID string
		Failures, DelayS, Live      int
		Last                        *time.Time
		Outcome, Error, Paused      *string
		PausedAt                    *time.Time
	}
	rows, err := collect[row](ctx, s, `select d.kind, d.name, d.body, d.state, coalesce(town.id_of(d.kind, d.name), ''),
		coalesce((d.live->>'failures')::int, 0), coalesce((d.live->>'delay_s')::int, 0),
		(select count(*)::int from town.work w where w.watch = d.name or w.key = 'job/' || d.name),
		greatest(f.at, r.at), r.labels->>'outcome', r.body->>'error', p.labels->>'note', p.at
		from town.defs d
		left join lateral (select at from town.record where kind = 'unit' and name = 'fire' and labels->>(d.kind) = d.name order by at desc limit 1) f on true
		left join lateral (select at, labels, body from town.record where kind = 'watch' and name = d.name and labels->>'run' = 'tick' order by at desc, id desc limit 1) r on true
		left join lateral (select labels, at from town.record where kind = 'control' and name = 'pause' and run = d.kind || ':' || d.name
			and labels->>'outcome' = 'done' order by at desc limit 1) p on d.state = 'paused'
		where d.kind in ('watch', 'job') and d.state in ('active', 'paused') order by d.kind desc, d.name`)
	if err != nil {
		return nil, err
	}
	out := []client.Schedule{}
	now := time.Now()
	for _, x := range rows {
		sc := client.Schedule{ID: x.ID, Name: x.Name, Kind: x.Kind, State: x.State, Last: x.Last, Failures: x.Failures, DelayS: x.DelayS, LiveWorks: x.Live}
		var every time.Duration
		if x.Kind == town.JobKind {
			if j, err := town.ParseJob(x.Body, nil); err == nil {
				every = j.Every
			}
		} else if w, err := watch.Parse(x.Body); err == nil {
			every = w.Every
		}
		_, every = flow.Cron(every)
		sc.Every = town.Every(every)
		if x.Error != nil {
			sc.LastError = masked(runes.Cut(*x.Error, 300, "…"))
		}
		switch {
		case x.State == "paused":
			if x.PausedAt != nil {
				sc.Paused = &client.Paused{At: *x.PausedAt, Note: deref(x.Paused)}
			}
		case x.Outcome != nil && *x.Outcome == "waiting":
			sc.State, sc.WaitingOn = "waiting", runes.Cut(sc.LastError, 80, "…")
		case x.DelayS > 0:
			sc.State = "backoff"
		}
		if x.State != "paused" {
			sc.Next = flow.NextTick(every, now)
			if x.Last != nil && x.DelayS > 0 {
				if after := x.Last.Add(time.Duration(x.DelayS) * time.Second); sc.Next.Before(after) {
					sc.Next = flow.NextTick(every, after.Add(-time.Nanosecond))
				}
			}
			sc.Controls = []client.Control{client.DefControl("fire", x.ID, x.Kind, x.Name), client.DefControl("pause", x.ID, x.Kind, x.Name)}
		} else {
			sc.Controls = []client.Control{client.DefControl("resume", x.ID, x.Kind, x.Name)}
		}
		out = append(out, sc)
	}
	up := client.Schedule{Name: "upkeep", Kind: "upkeep", Every: "daily at 03:30 UTC", State: "active"}
	s.Pool.QueryRow(ctx, `select max(at) from town.record where kind = 'unit' and name = $1`, flow.UnitPrune).Scan(&up.Last)
	day := now.UTC().Truncate(24 * time.Hour).Add(3*time.Hour + 30*time.Minute)
	if !day.After(now) {
		day = day.Add(24 * time.Hour)
	}
	up.Next = day
	return append(out, up), nil
}

func deref(p *string) string {
	if p == nil {
		return ""
	}
	return *p
}

// finished are the Works that ended (only the one whose workflow id is ref, when set), newest
// first, from their records of kind work, each with its knowledge node when it exists.
func (s *Server) finished(ctx context.Context, ref string, limit int) ([]client.Finished, error) {
	return collect[client.Finished](ctx, s, `select coalesce(town.id_of('work', r.work), ''), r.work, 'record-' || r.id, r.name,
		coalesce(n.title, ''), r.at, coalesce(r.labels->>'outcome', ''), coalesce(r.labels->>'reason', ''), coalesce(r.labels->>'closed', ''), coalesce(r.labels->>'source', ''),
		coalesce(r.labels->>'watch', ''), coalesce((r.measures->>'rounds')::int, 0), coalesce((r.measures->>'cost_usd')::float8, 0), coalesce(n.id, '')
		from town.record r left join knowledge.nodes n on n.id = 'work/' || town.id_of('work', r.work)
		where r.kind = $1 and ($2 = '' or r.work = $2) order by r.at desc limit $3`, flow.RecordWork, ref, limit)
}

// townLine is the header: health from the problems, the kill switch, runners heard from, today's
// spend from the cost records, and the counts.
func (s *Server) townLine(ctx context.Context, h client.Hall) (client.TownLine, error) {
	t := client.TownLine{Health: "running", Works: len(h.Works), NeedYou: len(h.Inbox), Stop: s.stopSetting(ctx)}
	if s.Town != nil {
		t.Name, t.LimitUSD = s.Town.Name, s.Town.Limits.TownDayUSD
		for _, r := range s.Town.Runners {
			t.Runners += r.Instances()
		}
	}
	err := s.Pool.QueryRow(ctx, `select (select count(*) from town.defs where kind = 'runner' and (live->>'seen')::timestamptz > now() - interval '60 seconds'),
		coalesce(sum((measures->>'cost_usd')::float8), 0), count(*)::int,
		coalesce(sum((measures->>'tokens_in')::bigint + (measures->>'tokens_out')::bigint), 0)::bigint
		from town.record where kind = $1 and `+flow.Today, flow.RecordCost).Scan(&t.Seen, &t.TodayUSD, &t.Runs, &t.Tokens)
	for _, p := range h.Problems {
		switch {
		case p.Severity == "broken":
			t.NeedYou++
			t.Health = "broken"
		case p.Severity == "degraded" && t.Health != "broken":
			t.Health = "degraded"
		}
	}
	if t.Stop != nil {
		t.Health = "stopped"
	}
	return t, err
}

// residents are the town's standing residents: the Mayor (its last turn, its turns running now),
// the Doctor (its newest round), upkeep (its schedule) and each runner (heard from in the last
// minute or not).
func (s *Server) residents(ctx context.Context, h client.Hall) ([]client.Resident, error) {
	model := func(p string) string {
		if s.Town == nil {
			return ""
		}
		return s.Town.AgentSettings(p).Model
	}
	mayor := client.Resident{Name: "the Mayor", What: model("mayor"), Alive: true, Schedule: "a turn at a time, in each Work"}
	doc := client.Resident{Name: "the Doctor", What: "no AI", Schedule: "the town starting, every hour, pw doctor, and before a watch ticks"}
	var turn, cause, state *string
	var round *time.Time
	err := s.Pool.QueryRow(ctx, `select j.at, j.labels->>'outcome', d.at, d.name, d.labels->>'state', r.at from (select 1) x
		left join lateral (select at, labels from town.record where kind = 'unit' and name = $1 order by at desc limit 1) j on true
		left join lateral (select at, name, labels from town.record where kind = $2 order by at desc limit 1) d on true
		left join lateral (select at from town.record where kind = $2 and name in ('start', 'hourly') order by at desc limit 1) r on true`,
		flow.UnitJudge, flow.RecordHealth).Scan(&mayor.Last, &turn, &doc.Last, &cause, &state, &round)
	running := 0
	for _, w := range h.Works {
		for _, r := range w.Runs {
			if r.Kind == "mayor" {
				running++
			}
		}
	}
	mayor.Result = fmt.Sprintf("%d turns running now", running)
	if turn != nil {
		mayor.Result = "its last turn: " + *turn + "; " + mayor.Result
	}
	if state != nil && cause != nil {
		doc.Result = *state + ", " + *cause
	}
	if round != nil && time.Since(*round) < time.Hour {
		next := round.Add(time.Hour)
		doc.Next, doc.Alive = &next, true
	}
	out := []client.Resident{mayor, doc}
	for _, sc := range h.Schedules {
		if sc.Kind == "upkeep" {
			out = append(out, client.Resident{Name: "upkeep", What: "no AI", Alive: true, Schedule: sc.Every, Last: sc.Last, Next: &sc.Next})
		}
	}
	type rr struct {
		Name, Place string
		Serves      []string
		Seen, Since *time.Time
		Version     string
	}
	rs, e := collect[rr](ctx, s, `select doc->>'name', coalesce(doc->>'place', ''), coalesce(array(select jsonb_array_elements_text(doc->'serves')), '{}'),
		(live->>'seen')::timestamptz, (live->>'started_at')::timestamptz, coalesce(live->>'version', '') from town.defs where kind = 'runner' order by 1`)
	for _, r := range rs {
		x := client.Resident{Name: "runner " + r.Name, What: cmp.Or(r.Place, "runner") + ", serves " + strings.Join(r.Serves, ", "),
			Alive: r.Seen != nil && time.Since(*r.Seen) < time.Minute, Schedule: "always on: takes runs off its queues", Last: r.Seen}
		if r.Since != nil {
			x.Result = "up since " + r.Since.Local().Format("2006-01-02 15:04")
		}
		if r.Version != "" {
			x.Result = strings.TrimPrefix(x.Result+" · "+r.Version, " · ")
		}
		x.What += s.holds(ctx, r.Name)
		out = append(out, x)
	}
	if s.Town != nil { // a runner of town.yaml never heard from
		for _, r := range s.Town.Runners {
			if !slices.ContainsFunc(rs, func(x rr) bool { return x.Name == r.Name }) {
				out = append(out, client.Resident{Name: "runner " + r.Name, What: r.Where + ", serves " + strings.Join(r.Serves, ", ") + s.holds(ctx, r.Name),
					Schedule: "always on: takes runs off its queues", Result: "never heard from"})
			}
		}
	}
	return out, cmp.Or(err, e)
}

// holds is ", holds a, b" for a runner holding connections, with the calls waiting for it.
func (s *Server) holds(ctx context.Context, runner string) string {
	if s.Town == nil {
		return ""
	}
	held := slices.Sorted(maps.Keys(s.Town.Held(runner)))
	var waiting int
	s.Pool.QueryRow(ctx, `select count(*) from town.handoffs where runner = $1 and state = 'queued'`, runner).Scan(&waiting)
	out := map[bool]string{true: ", holds " + strings.Join(held, ", ")}[len(held) > 0]
	return out + map[bool]string{true: fmt.Sprintf(", %d calls waiting for it", waiting)}[waiting > 0]
}
