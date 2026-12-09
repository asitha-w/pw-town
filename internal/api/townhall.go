package api

// The Town Hall snapshot and its stream: one call returns what needs the
// overseer and what runs now; one stream says which parts changed.

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/dbos-inc/dbos-transact-golang/dbos"
	"github.com/jackc/pgx/v5"

	"github.com/asitha-w/pw-town/internal/api/client"
	"github.com/asitha-w/pw-town/internal/flow"
	"github.com/asitha-w/pw-town/internal/inbox"
	"github.com/asitha-w/pw-town/internal/runes"
	"github.com/asitha-w/pw-town/internal/town"
)

// hallTable says, for each kind of row that needs the overseer or reports a problem, its severity,
// the generic command that answers it, and the effect: what acting on it does.
var hallTable = map[string][3]string{
	"inbox:approval:def/watch":   {"blocked", "pw watch approve <name>", "more reach"},
	"inbox:direction:question":   {"blocked", `pw reply <item> "<text>"`, "reply"},
	"inbox:direction:plan":       {"blocked", "pw plan submit <inv> <file>", "reply"},
	"inbox:direction:runner":     {"blocked", "pw up", "repair"},
	"inbox:direction:answer":     {"blocked", "pw inbox done <item>", "yours to do"},
	"inbox:merge:answer":         {"blocked", "pw inbox done <item>", "yours to do"},
	"inbox:approval:answer":      {"blocked", "pw inbox done <item>", "yours to do"},
	"problem:core-down":          {"broken", "pw doctor", "repair"},
	"problem:postgres-down":      {"broken", "pw up", "repair"},
	"problem:config-invalid":     {"broken", "pw config validate", "repair"},
	"problem:runner-missing":     {"broken", "pw config apply", "repair"},
	"problem:local-runner-dead":  {"broken", "pw config apply", "repair"},
	"problem:queue-unserved":     {"broken", "pw config apply", "repair"},
	"problem:connection-failing": {"broken", "pw connection login <name>", "more reach"},
	"problem:claude-auth":        {"broken", "pw secret claude", "more reach"},
	"problem:town-stopped":       {"degraded", "pw start", "repair"},
	"problem:spend-over":         {"degraded", "pw config set limits...", "more reach"},
	"problem:watch-failing":      {"degraded", "pw watch show <name>", "to read"},
	"problem:queue-backed-up":    {"degraded", "pw config set runners.<n>.count <k>", "repair"},
	"problem:workflow-stuck":     {"degraded", "pw down, then pw up", "repair"},
	"problem:investigation-dead": {"degraded", "pw thread reinvestigate <thread>", "repair"},
	"problem:config-drift":       {"degraded", "pw config apply", "repair"},
	"problem:disk-low":           {"degraded", "free disk space", "repair"},
	"problem:claude-limited":     {"note", "wait", "to read"},
	"problem:spend-near":         {"note", "none", "to read"},
	"expired":                    {"note", "none", "to read"},
}

var severityRank = map[string]int{"blocked": 0, "broken": 1, "degraded": 2, "note": 3}

// hall is the snapshot's cache and the stream's one LISTEN connection.
type hall struct {
	build sync.Mutex // held while the snapshot is built
	at    time.Time
	snap  client.TownHall
	stale atomic.Bool     // a notice arrived since the last build
	mu    sync.Mutex      // the streams
	subs  []chan []string // oldest first
	stop  context.CancelFunc
	ready chan struct{}
}

const hallCache = time.Second

func (s *Server) townhall(w http.ResponseWriter, r *http.Request) {
	th, err := s.TownHall(r.Context())
	if err != nil {
		fail(w, http.StatusInternalServerError, err.Error())
		return
	}
	s.reply(w, r, http.StatusOK, th)
}

// TownHall is the snapshot, built at most once a second.
func (s *Server) TownHall(ctx context.Context) (client.TownHall, error) {
	s.hall.build.Lock()
	defer s.hall.build.Unlock()
	if !s.hall.stale.Swap(false) && time.Since(s.hall.at) < hallCache {
		return s.hall.snap, nil
	}
	ctx, cancel := context.WithTimeout(ctx, 8*time.Second)
	defer cancel()
	th, err := s.buildHall(ctx)
	if err == nil {
		s.hall.snap, s.hall.at = th, time.Now()
	}
	return th, err
}

func (s *Server) buildHall(ctx context.Context) (th client.TownHall, err error) {
	th.At = time.Now().UTC()
	q := func(part string, f func() error) {
		if e := f(); e != nil && err == nil {
			err = fmt.Errorf("%s: %w", part, e)
		}
	}
	q("attention", func() (e error) { th.Attention, e = s.attention(ctx, s.Problems(ctx)); return })
	q("agents", func() (e error) { th.Agents, e = s.agents(ctx); return })
	q("watches", func() (e error) { th.Watches, e = s.watchLane(ctx); return })
	q("threads", func() (e error) {
		// what the town works on now: the live ones and the ones not yet seen. A gone Thread you have
		// seen is finished: Town knowledge holds what it found, and upkeep lets go of it
		th.Threads, e = collect[client.ThreadRow](ctx, s, `select id, title, case when gone_at is null then 'live' else 'gone' end,
			seen_at is not null or standing, work, coalesce(watch, ''), key, coalesce(summary, ''), findings, grouped, first_seen_at,
			coalesce(investigation, ''), standing, coalesce(theme, ''), exists (select 1 from town.inbox b where b.thread_id = t.id
				and b.state = 'open' and b.addressee in ('session', 'overseer')) from town.threads t
			where gone_at is null or seen_at is null
			order by standing, gone_at is not null, first_seen_at desc limit 200`)
		return
	})
	// Just happened
	q("recent", func() (e error) {
		th.Recent, e = collect[client.Recent](ctx, s, `select * from (
			select t.ended_at, 'finding', left(t.result->>'finding', 300), 'task:' || t.id, coalesce(i.thread_id, '') from town.tasks t
				left join town.investigations i on i.id = t.investigation
				where t.kind = 'step' and t.state = 'done' and t.ended_at is not null and t.result->>'finding' is not null
			union all select gone_at, 'gone', title, coalesce('watch:' || watch, ''), id from town.threads where gone_at is not null
			union all select closed_at, coalesce(outcome, 'closed'), left(coalesce(answer, stop_reason, ''), 300), coalesce(answered_by, ''),
				thread_id from town.investigations where closed_at is not null
			union all select seen_at, 'seen', title, coalesce(seen_by, ''), id from town.threads where seen_at is not null
			union all select (live->>'approved_at')::timestamptz, 'approved', kind || ' ' || name || ' v' || version, 'overseer', ''
				from town.defs where live ? 'approved_at') x order by 1 desc limit 20`)
		return
	})
	q("investigations", func() (e error) { th.Investigations, e = s.investigations(ctx); return })
	q("town", func() (e error) { th.Town, e = s.townLine(ctx, th); return })
	q("residents", func() (e error) { th.Residents, e = s.residents(ctx, th); return })
	return th, err
}

// collect runs sql and scans each row into T by position.
func collect[T any](ctx context.Context, s *Server, sql string, args ...any) ([]T, error) {
	rows, err := s.Pool.Query(ctx, sql, args...)
	if err != nil {
		return nil, err
	}
	out, err := pgx.CollectRows(rows, pgx.RowToStructByPos[T])
	if out == nil {
		out = []T{}
	}
	return out, err
}

func (s *Server) townLine(ctx context.Context, th client.TownHall) (client.TownLine, error) {
	t := client.TownLine{Health: "running"}
	for _, tp := range th.Threads { // a standing Thread (a watch's own, Town Health) is not a finding
		if !tp.Standing && tp.State == "live" {
			t.Threads++
		}
	}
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
	if st := s.stopSetting(ctx); st != nil {
		t.Stopped, t.Stop = true, st
	}
	for _, a := range th.Attention {
		if a.Severity == "blocked" || a.Severity == "broken" {
			t.NeedYou++
		}
		switch {
		case a.Source != "problem" || t.Health == "broken":
		case a.Severity == "broken":
			t.Health = "broken"
		case a.Severity != "note":
			t.Health = "degraded"
		}
	}
	if t.Stopped {
		t.Health = "stopped"
	}
	return t, err
}

// residents are the town's standing residents: the Doctor (a loop in a local runner, no AI), the
// theme filer and the Mayor (agents on their profile's model) and upkeep (a daily schedule, no AI),
// with what the town recorded of each: the newest health report and the newest round (start or
// hourly, the next comes an hour after it ends), the newest theme run's record, upkeep's schedule
// and the Mayor's last turn and the turns running now. Each read is the newest row of an index: cheap on every tick.
func (s *Server) residents(ctx context.Context, th client.TownHall) ([]client.Resident, error) {
	model := func(p string) string {
		if s.Town == nil {
			return ""
		}
		return s.Town.AgentSettings(p).Model
	}
	doc := client.Resident{Name: "Doctor", What: "no AI", Starts: "the town starting, every hour, pw doctor, and a watch's tick (its connections)",
		When: "within the hour after its last round"}
	theme := client.Resident{Name: "Theme filer", What: model("theme"), Starts: "a Thread opening (intake), or pw themes sort", When: "when a Thread opens"}
	up := client.Resident{Name: "Upkeep", What: "no AI", Starts: "its daily schedule " + flow.ScheduleUpkeep}
	mayor := client.Resident{Name: "Mayor", What: model("mayor"), Starts: "each investigation, a turn at a time", When: "per investigation"}
	var round *time.Time
	var docCause, docState, themeOut, turn *string
	var filed, asked *float64
	err := s.Pool.QueryRow(ctx, `select d.at, d.cause, d.state, r.at, t.at, t.labels->>'outcome', (t.measures->>'filed')::float8,
		(t.measures->>'threads')::float8, j.at, j.labels->>'outcome' from (select 1) x
		left join lateral (select at, name as cause, labels->>'state' as state from town.record where kind = $4 order by at desc limit 1) d on true
		left join lateral (select at from town.record where kind = $4 and name in ('start', 'hourly') order by at desc limit 1) r on true
		left join lateral (select at, labels, measures from town.record where kind = $1 and name = $2 order by at desc limit 1) t on true
		left join lateral (select at, labels from town.record where kind = $1 and name = $3 order by at desc limit 1) j on true`,
		flow.RecordUnit, flow.UnitTheme, flow.UnitJudge, flow.RecordHealth).Scan(&doc.Last, &docCause, &docState, &round, &theme.Last, &themeOut, &filed, &asked, &mayor.Last, &turn)
	if docCause != nil && docState != nil {
		doc.Result = *docState + ", " + *docCause
	}
	if round != nil && time.Since(*round) < time.Hour { // an older round's next is overdue: no time to promise
		next := round.Add(time.Hour)
		doc.Next = &next
	}
	if themeOut != nil {
		theme.Result = *themeOut
		if filed != nil && asked != nil {
			theme.Result += fmt.Sprintf(", filed %.0f of %.0f", *filed, *asked)
		}
	}
	for _, n := range th.Watches.Next {
		if n.Kind == "upkeep" {
			up.Last = n.Last
			if !n.At.IsZero() {
				up.Next = &n.At
			}
		}
	}
	running := 0
	for _, a := range th.Agents.Rows {
		if a.Kind == "mayor" && a.Task != "" {
			running++
		}
	}
	if turn != nil {
		mayor.Result = "its last turn: " + *turn
	}
	mayor.When = fmt.Sprintf("per investigation; %d running now", running)
	return []client.Resident{doc, theme, up, mayor}, err
}

// attention is the open inbox rows for the session and the overseer, the ones expired in the last
// day, and the core's problems, folded and sorted by hallTable.
func (s *Server) attention(ctx context.Context, ps []town.Problem) ([]client.Attention, error) {
	// Until mapped below, Key holds "<kind> <subject> <what>", Severity the row's state and Link the
	// Thread's key.
	rows, err := collect[client.Attention](ctx, s, `select id, 'inbox', kind || ' ' || subject || ' ' || `+inbox.WhatSQL+`, state, title, body, author,
		coalesce(command, ''), addressee = 'overseer', thread_id, created_at, expires_at, on_timeout, kind, subject, '', '', '', null::jsonb,
		coalesce((select tp.title from town.threads tp where tp.id = b.thread_id and not tp.standing), ''), `+inbox.ShortSQL+`, '',
		coalesce((select tp.key from town.threads tp where tp.id = b.thread_id), '') from town.inbox b
		where addressee in ('session', 'overseer') and (state = 'open' or (state = 'expired' and expires_at > now() - interval '24 hours'))`)
	if err != nil {
		return nil, err
	}
	out := []client.Attention{}
	approvalConfig := false
	for _, a := range rows {
		kind, rest, _ := strings.Cut(a.Key, " ")
		subject, what, _ := strings.Cut(rest, " ")
		_, sid, _ := strings.Cut(subject, ":")
		a.Key = inboxKey(kind, subject, what)
		switch {
		case a.Severity == "expired":
			a.Key, a.Command = "expired", ""
		case a.Key == "inbox:approval:config":
			approvalConfig = true
		}
		row, ok := hallTable[a.Key]
		if !ok {
			continue // not a state the page shows
		}
		a.Severity, a.Effect = row[0], row[2]
		if a.Key != "expired" {
			a.Ask, a.Link, a.Command = inbox.Shows(a.ID, a.Kind, a.Subject, a.Title, a.Body, a.Command, a.Link, what != "")
		}
		if a.Key == "expired" {
			a.Kind = "expired"
		} else if a.Severity == "blocked" {
			s.what(ctx, &a)
		}
		if a.Command == "" && a.Key != "expired" {
			inv, _ := strings.CutPrefix(subject, "inv:")
			a.Command = strings.NewReplacer("<item>", a.ID, "<thread>", a.Thread, "<inv>", inv, "<id>", sid).Replace(row[1])
		}
		a.Command = strings.ReplaceAll(a.Command, "{id}", a.ID)
		out = append(out, a)
	}
	for _, p := range ps {
		row, ok := hallTable["problem:"+p.ID]
		if !ok || p.ID == "power-pending" && approvalConfig {
			continue
		}
		since, _ := time.Parse(time.RFC3339, p.Since) // zero when the check does not know: no age shown
		out = append(out, client.Attention{ID: p.ID + ":" + p.Subject, Source: "problem", Key: "problem:" + p.ID, Severity: row[0],
			Title: p.Title, Body: p.Evidence, Author: "core", Command: p.Fix, ByOverseer: p.Class == "overseer", Since: since,
			Kind: "problem", Effect: row[2], Asker: "the town's checks"})
	}
	slices.SortStableFunc(out, func(a, b client.Attention) int {
		return cmp.Or(cmp.Compare(severityRank[a.Severity], severityRank[b.Severity]), b.Since.Compare(a.Since), cmp.Compare(a.ID, b.ID)) // newest on top
	})
	return out, nil
}

// idRef is GET /v1/id/{id}: what an id the town issued (run-12, watch-3, connection-3) names.
func (s *Server) idRef(w http.ResponseWriter, r *http.Request) {
	x := client.IDRef{ID: strings.ToLower(r.PathValue("id"))}
	if err := s.Pool.QueryRow(r.Context(), `select ref from town.enums where set = 'id' and value = $1 and ref is not null`, x.ID).Scan(&x.Ref); err != nil {
		fail(w, http.StatusNotFound, "no such id: "+x.ID)
		return
	}
	x.Kind = x.ID[:strings.LastIndex(x.ID, "-")]
	s.reply(w, r, http.StatusOK, x)
}

// inboxKey is an inbox row's key in hallTable.
func inboxKey(kind, subject, what string) string {
	sk, rest, _ := strings.Cut(subject, ":")
	switch {
	case what != "":
		return "inbox:" + kind + ":" + what // a direction a workflow waits on: plan, question, runner
	case sk == "inv" || sk == "notice":
		return "inbox:" + kind + ":answer" // what an answer or a watch's notice asks
	case kind != "approval":
		return "inbox:" + kind
	}
	if sk == "def" {
		k, _, _ := strings.Cut(rest, "/")
		return "inbox:approval:def/" + k
	}
	return "inbox:approval:" + sk
}

// quietAfter: a running step whose last progress is older is marked quiet.
const quietAfter = 2 * time.Minute

// agents: running and parked tasks, and investigations with no live task (State is their Thread's).
func (s *Server) agents(ctx context.Context) (client.Agents, error) {
	a := client.Agents{Rows: []client.AgentRow{}}
	rows, err := s.Pool.Query(ctx, `select t.id, case when t.profile = 'mayor' then 'mayor' else t.kind end, t.state,
		coalesce(t.investigation, ''), coalesce(i.thread_id, ''), coalesce(t.step, ''), coalesce(t.profile, ''), '',
		t.started_at, coalesce(t.progress, '{}'), coalesce((select b.id from town.inbox b where b.subject = 'task:' || t.id
		and b.state = 'open' and b.addressee in ('session', 'overseer') order by b.created_at desc limit 1), ''),
		coalesce(town.id_of('run', t.id), ''), coalesce(t.name, ''), coalesce(tp.title, '')
		from town.tasks t left join town.investigations i on i.id = t.investigation
		left join town.threads tp on tp.id = i.thread_id
		where t.kind = 'step' and t.state in ('running', 'parked')
		union all select '', 'investigation', tp.work, i.id, i.thread_id, '', '', '', i.created_at, '{}', '',
		coalesce(town.id_of('investigation', i.id), ''), '', tp.title from town.investigations i
		join town.threads tp on tp.id = i.thread_id where i.outcome is null
		and not exists (select 1 from town.tasks t where t.investigation = i.id and t.state in ('running', 'parked'))
		order by 9 desc`)
	if err != nil {
		return a, err
	}
	for rows.Next() {
		var x client.AgentRow
		var progress json.RawMessage
		if err := rows.Scan(&x.Task, &x.Kind, &x.State, &x.Investigation, &x.Thread, &x.Step, &x.Profile, &x.Runner, &x.Started,
			&progress, &x.WaitingOn, &x.Short, &x.Name, &x.Title); err != nil {
			rows.Close()
			return a, err
		}
		var p struct {
			Turns int       `json:"turns"`
			Cost  float64   `json:"cost_usd"`
			Last  string    `json:"last"`
			At    time.Time `json:"at"`
		}
		json.Unmarshal(progress, &p)
		x.Turns, x.CostUSD, x.Last = p.Turns, p.Cost, runes.Cut(p.Last, 80, "…")
		x.Quiet = x.State == "running" && time.Since(cmp.Or(p.At, x.Started)) > quietAfter
		switch {
		case x.Task == "":
		case x.State == "parked":
			a.Waiting++
		default:
			a.Running++
		}
		a.Rows = append(a.Rows, x)
	}
	rows.Close()
	if err = rows.Err(); err != nil || s.Core == nil { // DBOS is there once the core has launched it
		return a, err
	}
	if a.Queued, err = stepsQueued(s.dbosCtx()); err != nil {
		return a, err
	}
	return a, s.runnersOf(ctx, a.Rows)
}

// runnersOf names, for each step row, the runner whose executor DBOS says runs it.
func (s *Server) runnersOf(ctx context.Context, rows []client.AgentRow) error {
	var ids []string
	for _, x := range rows {
		if x.Task != "" {
			ids = append(ids, x.Task)
		}
	}
	if len(ids) == 0 {
		return nil
	}
	ws, err := dbos.ListWorkflows(s.dbosCtx(), dbos.WithFilterWorkflowIDs(ids...), dbos.WithFilterLoadInput(false), dbos.WithFilterLoadOutput(false))
	if err != nil {
		return err
	}
	rs, err := liveRunners(ctx, s)
	if err != nil {
		return err
	}
	names, by := map[string]string{}, map[string]string{}
	for _, r := range rs {
		names[r.ID] = r.Name
	}
	for _, w := range ws {
		by[w.ID] = cmp.Or(names[w.ExecutorID], w.ExecutorID)
	}
	for i := range rows {
		rows[i].Runner = by[rows[i].Task]
	}
	return nil
}

// watchLane is the watches lane: every runner, each watch's next tick, the runs in flight, the queues.
func (s *Server) watchLane(ctx context.Context) (d client.WatchLane, err error) {
	d.Rows, d.Runners = []client.RunningWatch{}, []client.RunnerRow{}
	var runners []town.Runner
	if s.Town != nil {
		runners = s.Town.Runners
	}
	for _, r := range runners { // every runner of town.yaml, heard from or not
		x := client.RunnerRow{Name: r.Name, Where: r.Where, Serves: r.Serves}
		s.Pool.QueryRow(ctx, `select seen > now() - interval '60 seconds', seen, (live->>'started_at')::timestamptz, live->>'version'
			from town.defs, lateral (select (live->>'seen')::timestamptz seen) x where kind = 'runner' and doc->>'name' = $1
			order by seen desc limit 1`, r.Name).Scan(&x.Attached, &x.LastSeen, &x.Started, &x.Version)
		d.Runners = append(d.Runners, x)
	}
	// Every watch that is active or paused. Its next tick is the next point of its schedule's grid
	// (flow.Cron); in backoff, the first point after the backoff ends. It waits on the first of its
	// connections whose newest check failed.
	rows, err := s.Pool.Query(ctx, `select d.name, coalesce((d.doc->>'every')::bigint, 0), case when d.state <> 'active' then d.state
			when c.x is not null then 'waiting' when d.live ? 'until' then 'backoff' else 'active' end,
		(select max(at) from town.record where kind = $1 and name = d.name and labels->>'run' = 'tick'), (d.live->>'until')::timestamptz,
		coalesce(town.id_of('watch', d.name), ''), coalesce(c.x, ''), coalesce((d.live->>'failures')::int, 0)
		from town.defs d left join lateral (select x from jsonb_array_elements_text(d.doc->'connections') x where
			(select labels->>'ok' from town.record where kind = $2 and name = x and labels->>'section' = 'connection'
			order by at desc, id desc limit 1) = 'no' limit 1) c on true
		where d.kind = 'watch' and d.state in ('active', 'paused') order by d.state, d.name limit 50`, flow.RecordWatch, flow.RecordCheck)
	d.Next = []client.NextRun{}
	if err == nil {
		now := time.Now()
		for rows.Next() {
			x := client.NextRun{Kind: "watch"}
			var every time.Duration
			var until *time.Time
			if err = rows.Scan(&x.Name, &every, &x.State, &x.Last, &until, &x.Short, &x.WaitingOn, &x.Failures); err != nil {
				break
			}
			x.EveryMin, x.At = int(every/time.Minute), flow.NextTick(every, now)
			if until != nil && x.At.Before(*until) {
				x.At = flow.NextTick(every, until.Add(-time.Nanosecond))
			}
			d.Next = append(d.Next, x)
		}
		rows.Close()
		if err == nil {
			err = rows.Err()
		}
		for i := range d.Next {
			if d.Next[i].State == "paused" {
				d.Next[i].Paused = s.paused(ctx, "watch", d.Next[i].Name)
			}
		}
		sort.SliceStable(d.Next, func(i, j int) bool { // active first, each by its next tick
			if (d.Next[i].State == "paused") != (d.Next[j].State == "paused") {
				return d.Next[j].State == "paused"
			}
			return d.Next[i].At.Before(d.Next[j].At)
		})
	}
	if err != nil || s.Core == nil || s.Core.F == nil {
		d.Queues = []client.QueueRow{}
		return d, err
	}
	// the schedules: a watch's own adds its late figure and controls; a job's and upkeep's are rows
	sched, err := s.schedules(ctx)
	if err != nil {
		return d, err
	}
	for _, sc := range sched {
		if i := slices.IndexFunc(d.Next, func(n client.NextRun) bool { return sc.Kind == "watch" && n.Name == sc.Name }); i >= 0 {
			d.Next[i].LateMs, d.Next[i].Controls = sc.LateMs, sc.Controls
		} else if sc.Kind != "watch" {
			d.Next = append(d.Next, sc)
		}
	}
	ws, err := dbos.ListWorkflows(s.Core.F.Ctx, dbos.WithFilterName(flow.WfScript),
		dbos.WithFilterStatus(dbos.WorkflowStatusPending, dbos.WorkflowStatusEnqueued), dbos.WithFilterLoadOutput(false), dbos.WithFilterLimit(50))
	for _, w := range ws {
		run := runningWatch(w)
		s.Pool.QueryRow(ctx, `select town.id_of('run', $1)`, w.ID).Scan(&run.Short) // none before its task row
		d.Rows = append(d.Rows, run)
	}
	d.Running = len(d.Rows)
	if err != nil {
		return d, err
	}
	d.Queues, err = queueLoads(s.Core.F.Ctx, flow.QueuesOf(s.Town)...)
	return d, err
}

// runningWatch maps a pending script workflow.
func runningWatch(w dbos.WorkflowStatus) client.RunningWatch {
	x := client.RunningWatch{ID: w.ID, State: "running", Started: w.StartedAt}
	if w.Status == dbos.WorkflowStatusEnqueued {
		x.State, x.Started = "waiting for a runner", w.CreatedAt
	}
	b, _ := json.Marshal(w.Input)
	if str, ok := w.Input.(string); ok { // DBOS lists a JSON input as its text
		b = []byte(str)
	}
	var in struct{ Name, Kind string }
	json.Unmarshal(b, &in)
	x.Name, x.Run = in.Name, in.Kind
	return x
}

// The stream. hallParts maps a town_changed payload (a table) to the parts it changes.
var hallParts = map[string][]string{
	"inbox": {"header", "attention", "investigations"},
	"tasks": {"agents", "recent", "investigations"}, "threads": {"header", "threads", "recent", "agents", "investigations"},
	"defs": {"header", "attention", "agents", "watches", "recent"}, "record": {"header", "tabs", "attention", "watches"},
}

const (
	hallGather  = 300 * time.Millisecond
	hallTick    = 5 * time.Second
	hallStreams = 20
)

func (s *Server) townhallStream(w http.ResponseWriter, r *http.Request) {
	if !SameOrigin(r) {
		fail(w, http.StatusForbidden, "cross-origin stream refused")
		return
	}
	ch := s.subscribe()
	defer s.unsubscribe(ch)
	select {
	case _, ok := <-ch:
		if !ok { // the listener could not listen: say so, the page shows it after 30 s
			fail(w, http.StatusServiceUnavailable, "the core cannot listen for changes")
			return
		}
	default:
	}
	rc := http.NewResponseController(w)
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-store")
	send := func(event string, parts []string) bool {
		b, _ := json.Marshal(map[string][]string{"parts": parts})
		_, err := fmt.Fprintf(w, "event: %s\ndata: %s\n\n", event, b)
		return err == nil && rc.Flush() == nil
	}
	if !send("hello", nil) {
		return
	}
	t := time.NewTicker(hallTick)
	defer t.Stop()
	for {
		select {
		case parts, ok := <-ch:
			if !ok || !send("changed", parts) {
				return
			}
		case <-t.C:
			if !send("tick", nil) {
				return
			}
		case <-r.Context().Done():
			return
		}
	}
}

// SameOrigin: a request with no Origin (not a browser) passes; a browser's must be this host.
func SameOrigin(r *http.Request) bool {
	o := r.Header.Get("Origin")
	if o == "" {
		return true
	}
	u, err := url.Parse(o)
	return err == nil && u.Host == r.Host && (u.Scheme == "http" || u.Scheme == "https")
}

// subscribe adds a stream, closing the oldest past hallStreams, and starts the one listener with
// the first; it returns once the listener is listening (or after 2 s).
func (s *Server) subscribe() chan []string {
	h := &s.hall
	h.mu.Lock()
	ch := make(chan []string, 8)
	if len(h.subs) >= hallStreams {
		close(h.subs[0])
		h.subs = h.subs[1:]
	}
	h.subs = append(h.subs, ch)
	if h.stop == nil {
		ctx, cancel := context.WithCancel(context.Background())
		h.stop, h.ready = cancel, make(chan struct{})
		go s.listen(ctx, h.ready)
	}
	ready := h.ready
	h.mu.Unlock()
	select {
	case <-ready:
	case <-time.After(2 * time.Second):
	}
	return ch
}

func (s *Server) unsubscribe(ch chan []string) {
	h := &s.hall
	h.mu.Lock()
	defer h.mu.Unlock()
	if i := slices.Index(h.subs, ch); i >= 0 {
		h.subs = slices.Delete(h.subs, i, i+1)
	}
	if len(h.subs) == 0 && h.stop != nil {
		h.stop()
		h.stop = nil
	}
}

// listen holds one LISTEN town_changed connection while any stream is open; notices are gathered
// for hallGather and sent to every stream as the parts they change. When the connection breaks
// every stream ends, and the browsers' EventSource reconnects.
func (s *Server) listen(ctx context.Context, ready chan struct{}) {
	defer s.endStreams(ctx)
	conn, err := s.Pool.Acquire(ctx)
	if err != nil {
		return
	}
	defer conn.Release()
	if _, err := conn.Exec(ctx, "listen town_changed"); err != nil {
		return
	}
	defer conn.Exec(context.Background(), "unlisten town_changed")
	close(ready)
	pending := map[string]bool{}
	var flushAt time.Time
	for {
		wait := time.Hour
		if len(pending) > 0 {
			wait = time.Until(flushAt)
		}
		wctx, cancel := context.WithTimeout(ctx, wait)
		n, err := conn.Conn().WaitForNotification(wctx)
		cancel()
		switch {
		case err == nil:
			if len(pending) == 0 {
				flushAt = time.Now().Add(hallGather)
			}
			for _, p := range hallParts[n.Payload] {
				pending[p] = true
			}
		case ctx.Err() != nil || wctx.Err() == nil:
			return // stopped, or the connection broke
		case len(pending) > 0:
			s.broadcast(pending)
			pending = map[string]bool{}
		}
	}
}

// endStreams closes every stream of a listener that failed (not one stopped with its last stream).
func (s *Server) endStreams(ctx context.Context) {
	h := &s.hall
	h.mu.Lock()
	defer h.mu.Unlock()
	if ctx.Err() != nil {
		return
	}
	for _, ch := range h.subs {
		close(ch)
	}
	h.stop()
	h.subs, h.stop = nil, nil
}

func (s *Server) broadcast(pending map[string]bool) {
	parts := make([]string, 0, len(pending))
	for p := range pending {
		parts = append(parts, p)
	}
	slices.Sort(parts)
	h := &s.hall
	h.stale.Store(true) // the next read rebuilds
	h.mu.Lock()
	defer h.mu.Unlock()
	for _, ch := range h.subs {
		select {
		case ch <- parts:
		default: // a slow stream misses a notice; its next tick refetches
		}
	}
}
