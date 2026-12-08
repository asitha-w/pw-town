package flow

// Spend limits and the kill switch as the core checks them before new agent work starts: the
// wrapper (run.gate) before each round of steps and each Mayor turn.

import (
	"context"

	"github.com/asitha-w/pw-town/internal/inbox"
	"github.com/asitha-w/pw-town/internal/town"
)

// Halt reasons (investigations.stop_reason, tasks.fail_reason).
const (
	HaltKill  = "kill-switch"
	HaltSpend = "spend-limit"
)

// Halt says why no new agent work may start: HaltKill while the town is stopped (pw stop),
// HaltSpend when today's spend (UTC) of the town, or of the watch the work is for, has reached its
// limit (the Town Hall and pw now show that as the problem spend-over). "" lets the work start.
func (c *Core) Halt(ctx context.Context, q inbox.Q, watch string) (string, error) {
	var stopped bool
	var town, wday float64
	var day string
	err := q.QueryRow(ctx, `select exists (select 1 from town.settings where key = 'stopped'),
		coalesce((select sum(cost_usd) from town.usage where at >= date_trunc('day', now(), 'UTC')), 0)::float8,
		coalesce((select sum(cost_usd) from town.usage where watch = $1 and at >= date_trunc('day', now(), 'UTC')), 0)::float8,
		to_char(now() at time zone 'utc', 'YYYY-MM-DD')`, watch).Scan(&stopped, &town, &wday, &day)
	if err != nil || stopped {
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
