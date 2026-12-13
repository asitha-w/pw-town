package flow

// Spend limits and the kill switch as the core checks them before new agent work starts: the
// wrapper (run.gate) before each round of steps and each Mayor turn. pw stop halts the agent runs
// going (StopRuns) and holds every Work at its next gate; pw start wakes them (Wake).

import (
	"context"
	"errors"

	"github.com/dbos-inc/dbos-transact-golang/dbos"
	"github.com/jackc/pgx/v5"

	"github.com/asitha-w/pw-town/internal/town"
)

// Halt reasons: why a Work stopped, or a run did not start.
const (
	HaltKill  = "kill-switch"
	HaltSpend = "spend-limit"
)

// Halt says why no new agent work may start: HaltKill while the town is stopped (pw stop),
// HaltSpend when today's spend (UTC) of the town, or of the watch the work is for, has reached its
// limit (the problem spend-over), unless today is over: the day the overseer let it go on. ""
// lets the work start.
func (c *Core) Halt(ctx context.Context, q dbos.Querier, watch, over string) (string, error) {
	var stopped bool
	var town, wday float64
	var day string
	err := q.QueryRow(ctx, `select `+Stopped+`,
		`+Spent(Today)+`, `+Spent(`labels->>'watch' = $1 and `+Today)+`,
		to_char(now() at time zone 'utc', 'YYYY-MM-DD')`, watch).Scan(&stopped, &town, &wday, &day)
	if err != nil || stopped || day == over {
		return map[bool]string{true: HaltKill}[stopped], err
	}
	l := c.Town.Limits
	if l.TownDayUSD > 0 && town >= l.TownDayUSD || watch != "" && l.WatchDayUSD > 0 && wday >= l.WatchDayUSD {
		return HaltSpend, nil
	}
	return "", nil
}

// capped is an agent's settings with its per-run spend at most limits.run_usd.
func (c *Core) capped(a town.Agent) town.Agent {
	if l := c.Town.Limits.RunUSD; l > 0 && (a.MaxUSD <= 0 || a.MaxUSD > l) {
		a.MaxUSD = l
	}
	return a
}

// StopRuns cancels every agent run that is queued or running (pw stop): its runner kills its claude
// at its next progress post, and its Work, finding the town stopped, holds and runs the step again
// after pw start. Brokered commands still queued are cancelled too (each call is recorded lost); one
// already running finishes within its timeout. It returns how many agent runs it cancelled.
func (c *Core) StopRuns(ctx context.Context) (int, error) {
	ws, err := dbos.ListWorkflows(c.F.Ctx, dbos.WithFilterName(WfAgent), dbos.WithFilterStatus(dbos.WorkflowStatusPending,
		dbos.WorkflowStatusEnqueued), dbos.WithFilterLoadInput(false), dbos.WithFilterLoadOutput(false))
	cs, cerr := dbos.ListWorkflows(c.F.Ctx, dbos.WithFilterName(WfCommand), dbos.WithFilterStatus(dbos.WorkflowStatusEnqueued),
		dbos.WithFilterLoadInput(false), dbos.WithFilterLoadOutput(false))
	err = errors.Join(err, cerr)
	for _, w := range append(ws, cs...) {
		if err == nil {
			err = dbos.CancelWorkflow(c.F.Ctx, w.ID)
		}
	}
	return len(ws), err
}

// Wake sends pw start's word to every live Work, so one the kill switch holds goes on at once.
func (c *Core) Wake(ctx context.Context) error {
	rows, err := c.Pool.Query(ctx, `select id from town.work`)
	if err != nil {
		return err
	}
	ids, err := pgx.CollectRows(rows, pgx.RowTo[string])
	for _, id := range ids {
		if err == nil {
			err = dbos.Send(c.F.Ctx, id, true, MsgTown)
		}
	}
	return err
}
