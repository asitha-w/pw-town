package flow

// Spend limits and the kill switch as the core checks them before new agent work starts:
// the investigation before each round of steps and each Mayor turn.

import (
	"context"
	"fmt"

	"github.com/dbos-inc/dbos-transact-golang/dbos"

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
// limit; then it opens one advice row on Town Health per limit per day. "" lets the work start.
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
	name, spent, limit := "", 0.0, 0.0
	switch {
	case l.TownDayUSD > 0 && town >= l.TownDayUSD:
		name, spent, limit = "town_day_usd", town, l.TownDayUSD
	case watch != "" && l.WatchDayUSD > 0 && wday >= l.WatchDayUSD:
		name, spent, limit = "watch_day_usd", wday, l.WatchDayUSD
	default:
		return "", nil
	}
	body := fmt.Sprintf("Today's spend of $%.2f reached limits.%s ($%.2f). New agent steps are refused until tomorrow (UTC) or until the limit is raised.", spent, name, limit)
	if name == "watch_day_usd" {
		body = fmt.Sprintf("Investigations of watch %s spent $%.2f today, reaching limits.watch_day_usd ($%.2f). Its new agent steps are refused until tomorrow (UTC) or until the limit is raised.", watch, spent, limit)
	}
	_, err = inbox.Open(ctx, q, inbox.Item{WaitKey: "spend:" + name + ":" + day, Case: "cs-health", Kind: "advice", Addressee: "session",
		Subject: "limits:" + name, Body: body, Author: "core", Command: "pw config set limits." + name + " <usd>"})
	return HaltSpend, err
}

// gate is Halt as a saved step of the investigation.
func (r *inv) gate() (string, error) {
	r.gates++
	why, err := dbos.RunAsTransaction(r.ctx, r.c.F.DS, func(ctx context.Context, tx dbos.Tx) (string, error) {
		return r.c.Halt(ctx, tx, r.watch)
	}, dbos.WithStepName(fmt.Sprintf("gate:%d", r.gates)))
	r.halt = why
	return why, err
}

// capped is an agent's settings with its per-run spend at most limits.run_usd.
func (c *Core) capped(a town.Agent) town.Agent {
	if l := c.Town.Limits.RunUSD; l > 0 && (a.MaxUSD <= 0 || a.MaxUSD > l) {
		a.MaxUSD = l
	}
	return a
}
