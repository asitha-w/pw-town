package api

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"time"

	"github.com/dbos-inc/dbos-transact-golang/dbos"
	"github.com/jackc/pgx/v5"

	"github.com/asitha-w/pw-town/internal/flow"
	"github.com/asitha-w/pw-town/internal/runes"
	"github.com/asitha-w/pw-town/internal/town"
)

// coreCheck is one row of the catalogue found by the core.
type coreCheck func(ctx context.Context, s *Server) ([]town.Problem, error)

// coreChecks maps each catalogue id whose "found by" names the core to its check; TestCatalogue
// holds the keys to the table.
var coreChecks = map[string]coreCheck{
	"postgres-down":      checkPostgres,
	"runner-missing":     checkRunners,
	"queue-unserved":     checkQueues,
	"queue-backed-up":    checkQueues,
	"workflow-stuck":     checkStuck,
	"investigation-dead": checkDeadInvestigations,
	"connection-failing": checkConnections,
	"claude-auth":        checkClaude,
	"claude-limited":     checkClaude,
	"spend-near":         checkSpend,
	"spend-over":         checkSpend,
	"town-stopped":       checkStopped,
	"watch-failing":      checkWatches,
}

// Problems runs every core check once; a check that fails to run is itself not a problem row.
func (s *Server) Problems(ctx context.Context) []town.Problem {
	var out []town.Problem
	seen := map[string]bool{}
	ids := make([]string, 0, len(coreChecks))
	for id := range coreChecks {
		ids = append(ids, id)
	}
	slices.Sort(ids)
	for _, id := range ids {
		f := coreChecks[id]
		key := fmt.Sprintf("%p", f)
		if seen[key] {
			continue
		}
		seen[key] = true
		is, err := f(ctx, s)
		if err != nil {
			if s.Log != nil {
				s.Log.Warn("problem check", "id", id, "err", err)
			}
			continue
		}
		out = append(out, is...)
	}
	return out
}

// problems is GET /v1/problems: every problem the core finds now.
func (s *Server) problems(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
	defer cancel()
	out := s.Problems(ctx)
	if out == nil {
		out = []town.Problem{}
	}
	s.reply(w, r, http.StatusOK, out)
}

func checkPostgres(ctx context.Context, s *Server) ([]town.Problem, error) {
	if s.Pool == nil {
		return []town.Problem{town.NewProblem("postgres-down", "postgres", "The core has no database", "not connected", "")}, nil
	}
	if err := s.Pool.Ping(ctx); err != nil {
		return []town.Problem{town.NewProblem("postgres-down", "postgres", "The core cannot reach Postgres", err.Error(), "")}, nil
	}
	return nil, nil
}

type seenRunner struct {
	ID, Name string
	Serves   []string
	Seen     time.Time
}

func liveRunners(ctx context.Context, s *Server) ([]seenRunner, error) {
	return collect[seenRunner](ctx, s, `select id, name, serves, last_seen_at from town.runners`)
}

// problemRows runs a query and makes one problem of each row.
func problemRows(ctx context.Context, s *Server, sql string, row func(pgx.CollectableRow) (town.Problem, error), args ...any) ([]town.Problem, error) {
	rows, err := s.Pool.Query(ctx, sql, args...)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, row)
}

const seenWithin = 60 * time.Second

// served is the set of queues a live runner serves, plus core (the core serves it itself).
func served(rs []seenRunner) map[string]bool {
	q := map[string]bool{flow.QueueCore: true}
	for _, r := range rs {
		if time.Since(r.Seen) < seenWithin {
			for _, x := range r.Serves {
				q[x] = true
			}
		}
	}
	return q
}

func checkRunners(ctx context.Context, s *Server) ([]town.Problem, error) {
	if s.Town == nil || s.Pool == nil {
		return nil, nil
	}
	rs, err := liveRunners(ctx, s)
	if err != nil {
		return nil, err
	}
	byID := map[string]seenRunner{}
	for _, r := range rs {
		byID[r.ID] = r
	}
	var out []town.Problem
	for _, r := range s.Town.Runners {
		for i, id := range r.ExecutorIDs {
			x, ok := byID[id]
			if ok && time.Since(x.Seen) < seenWithin {
				continue
			}
			name := r.Name
			if r.Instances() > 1 {
				name = fmt.Sprintf("%s-%d", r.Name, i)
			}
			ev := "never seen"
			if ok {
				ev = "last heartbeat " + x.Seen.UTC().Format(time.RFC3339)
			}
			fix := ""
			if r.Where == "local" {
				fix = "pw runner restart " + r.Name
			}
			out = append(out, town.NewProblem("runner-missing", "runner:"+name, "Runner "+name+" is not seen", ev, fix))
		}
	}
	return out, nil
}

func checkQueues(ctx context.Context, s *Server) ([]town.Problem, error) {
	if s.Pool == nil {
		return nil, nil
	}
	rs, err := liveRunners(ctx, s)
	if err != nil {
		return nil, err
	}
	srv := served(rs)
	qs, err := queueLoads(s.dbosCtx())
	var is []town.Problem
	for _, q := range qs {
		if q.Waiting == 0 {
			continue
		}
		age := time.Duration(q.OldestS) * time.Second
		ev := fmt.Sprintf("%d waiting, oldest %s", q.Waiting, age)
		switch {
		case !srv[q.Name]:
			is = append(is, town.NewProblem("queue-unserved", "queue:"+q.Name, "Queue "+q.Name+" has work and no live runner", ev, ""))
		case q.Waiting > 20 || age > 10*time.Minute:
			is = append(is, town.NewProblem("queue-backed-up", "queue:"+q.Name, "Queue "+q.Name+" is backed up", ev, ""))
		}
	}
	return is, err
}

func checkStuck(ctx context.Context, s *Server) ([]town.Problem, error) {
	if s.Pool == nil {
		return nil, nil
	}
	ws, err := dbos.ListWorkflows(s.dbosCtx(), dbos.WithFilterStatus(dbos.WorkflowStatusPending),
		dbos.WithFilterLoadInput(false), dbos.WithFilterLoadOutput(false))
	var is []town.Problem
	for _, w := range ws {
		if !w.Deadline.IsZero() && w.Deadline.Before(time.Now()) && len(is) < 20 {
			is = append(is, town.NewProblem("workflow-stuck", "workflow:"+w.ID, "Workflow "+w.Name+" is past its timeout",
				"deadline "+w.Deadline.UTC().Format(time.RFC3339), ""))
		}
	}
	return is, err
}

// checkDeadInvestigations finds a running investigation whose workflow DBOS will not resume: it
// holds its Thread until you ask again.
func checkDeadInvestigations(ctx context.Context, s *Server) ([]town.Problem, error) {
	if s.Pool == nil {
		return nil, nil
	}
	rows, err := s.Pool.Query(ctx, `select id, thread_id from town.investigations where outcome is null order by id`)
	if err != nil {
		return nil, err
	}
	open, err := pgx.CollectRows(rows, pgx.RowToStructByPos[struct{ ID, Thread string }])
	if err != nil {
		return nil, err
	}
	ids := make([]string, len(open))
	for i, o := range open {
		ids[i] = o.ID
	}
	dead, err := flow.DeadWorkflows(s.dbosCtx(), ids)
	var is []town.Problem
	for _, o := range open {
		if st, ok := dead[o.ID]; ok && len(is) < 20 {
			is = append(is, town.NewProblem("investigation-dead", "investigation:"+o.ID, "Investigation "+o.ID+" on "+o.Thread+" stopped and was not closed",
				"workflow "+st, "pw thread reinvestigate "+o.Thread))
		}
	}
	return is, err
}

// checkConnections reads what the Doctor last saw: a connection whose check failed, and whose
// repair, if it has one, did not help.
func checkConnections(ctx context.Context, s *Server) ([]town.Problem, error) {
	if s.Pool == nil {
		return nil, nil
	}
	return problemRows(ctx, s, `select name, detail, fix from town.health where section = 'connection' and not ok order by name`,
		func(r pgx.CollectableRow) (town.Problem, error) {
			var name, detail, fix string
			err := r.Scan(&name, &detail, &fix)
			return town.NewProblem("connection-failing", "connection:"+name, "Connection "+name+" does not reach its system", detail, fix), err
		})
}

func firstLine(s string) string {
	for i, c := range s {
		if c == '\n' {
			s = s[:i]
			break
		}
	}
	return runes.Cut(s, 200, "")
}

// checkClaude reads the last agent run's fail_reason: 'claude-auth' or 'claude-limited'.
func checkClaude(ctx context.Context, s *Server) ([]town.Problem, error) {
	if s.Pool == nil {
		return nil, nil
	}
	var id, reason string
	err := s.Pool.QueryRow(ctx, `select id, coalesce(fail_reason,'') from town.tasks where kind = 'step'
		and ended_at is not null order by ended_at desc limit 1`).Scan(&id, &reason)
	if err != nil {
		return nil, nil // no runs yet
	}
	switch reason {
	case "claude-auth":
		return []town.Problem{town.NewProblem("claude-auth", "claude", "Claude refused the town's token", "run "+id, "")}, nil
	case "claude-limited":
		return []town.Problem{town.NewProblem("claude-limited", "claude", "Agent runs are rate limited", "run "+id, "")}, nil
	}
	return nil, nil
}

func checkSpend(ctx context.Context, s *Server) ([]town.Problem, error) {
	if s.Town == nil || s.Pool == nil || s.Town.Limits.TownDayUSD <= 0 {
		return nil, nil
	}
	var spent float64
	if err := s.Pool.QueryRow(ctx, `select coalesce(sum(cost_usd),0)::float8 from town.usage where at >= date_trunc('day', now(), 'UTC')`).Scan(&spent); err != nil {
		return nil, err
	}
	lim := s.Town.Limits.TownDayUSD
	ev := fmt.Sprintf("$%.2f of $%.2f today", spent, lim)
	switch {
	case spent >= lim:
		return []town.Problem{town.NewProblem("spend-over", "limits.town_day_usd", "Today's spend limit is reached", ev, "")}, nil
	case spent >= 0.8*lim:
		return []town.Problem{town.NewProblem("spend-near", "limits.town_day_usd", "Today's spend is near the limit", ev, "")}, nil
	}
	return nil, nil
}

func checkStopped(ctx context.Context, s *Server) ([]town.Problem, error) {
	if s.Pool == nil {
		return nil, nil
	}
	var v json.RawMessage
	var by string
	err := s.Pool.QueryRow(ctx, `select value, updated_by from town.settings where key = 'stopped'`).Scan(&v, &by)
	if err != nil {
		return nil, nil
	}
	return []town.Problem{town.NewProblem("town-stopped", "town", "The town is stopped", "stopped by "+by, "")}, nil
}

func checkWatches(ctx context.Context, s *Server) ([]town.Problem, error) {
	if s.Pool == nil {
		return nil, nil
	}
	return problemRows(ctx, s, `select name, failures, coalesce(last_error,'') from town.watch_state where delay_s > 0 order by name`,
		func(r pgx.CollectableRow) (town.Problem, error) {
			var name, e string
			var n int
			err := r.Scan(&name, &n, &e)
			return town.NewProblem("watch-failing", "watch:"+name, "Watch "+name+" is failing",
				fmt.Sprintf("%d failures in a row: %s", n, firstLine(e)), "pw watch show "+name), err
		})
}
