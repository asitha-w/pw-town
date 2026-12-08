package api

import (
	"cmp"
	"context"
	"fmt"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/asitha-w/pw-town/internal/api/client"
	"github.com/asitha-w/pw-town/internal/flow"
)

// The Trends tab: figures from town.telemetry alone, by day for the last 14 days and by week for
// the last 12 (UTC, weeks from Monday). Each figure is one SQL statement over flow.TelemetryFacts,
// shown under it, so a reader can run it on the table and get the same numbers. The tab draws one
// figure at a time as a chart (static/trends.js) from the same cells.

// trendSince is where the oldest week starts: the start of the reading.
const trendSince = `date_trunc('week', now(), 'UTC') - interval '1848 hours'`

const trendPeriods = `periods as (select 'day' as by, s, s + interval '24 hours' as e
	from generate_series(date_trunc('day', now(), 'UTC') - interval '312 hours', date_trunc('day', now(), 'UTC'), interval '24 hours') s
	union all select 'week', s, s + interval '168 hours' from generate_series(` + trendSince + `, date_trunc('week', now(), 'UTC'), interval '168 hours') s)`

// trend is one figure: grp names its columns (” for one column, head), val its number per period
// and column, where the facts it reads; form how the number is written.
type trend struct {
	key, title, about, head, grp, val, where, form string
}

func sumOf(k string) string { return "sum((f.measures->>'" + k + "')::float8)" }
func lbl(k string) string   { return "(f.labels->>'" + k + "')" }

const (
	unitIs      = "f.labels->>'kind' = 'unit' and "
	answered    = "f.name = 'answer' and (f.labels->>'outcome') = 'answered'"
	perPeriodOf = " over (partition by p.by, p.s)"
)

var trends = []trend{
	{"cost-answer", "Cost per answered Case", "The cost of every agent run in the period (Mayor turns, and runs that parked on a question: a continuation is a run of its own) over the investigations answered in it.",
		"USD", "''", "coalesce(" + sumOf("cost_usd") + " filter (where f.name = 'agent'), 0) / nullif(" + sumOf("n") + " filter (where " + answered + "), 0)",
		unitIs + "f.name in ('agent', 'answer')", "usd"},
	{"cost-profile", "Cost by role", "The cost of every agent run, parked ones too, by the profile (role) it ran under.", "", "coalesce(" + lbl("profile") + ", '-')", sumOf("cost_usd"),
		unitIs + "f.name = 'agent'", "usd"},
	{"cost-model", "Cost by model", "The cost of every agent run, parked ones too, by model.", "", "coalesce(" + lbl("model") + ", '-')", sumOf("cost_usd"), unitIs + "f.name = 'agent'", "usd"},
	{"cost-watch", "Cost by watch", "The cost of every agent run, parked ones too, by the watch the work was for.", "", "coalesce(" + lbl("watch") + ", 'no watch')", sumOf("cost_usd"),
		unitIs + "f.name = 'agent'", "usd"},
	{"queue-wait", "Queue wait", "Mean time an agent run or a watch script waited on its queue (waited_ms).", "", "f.name", sumOf("waited_ms") + " / nullif(" + sumOf("n") + ", 0)",
		unitIs + "f.name in ('agent', 'script')", "ms"},
	{"run-profile", "Agent run time by role", "Mean time an agent ran (ran_ms), by profile.", "", "coalesce(" + lbl("profile") + ", '-')", sumOf("ran_ms") + " / nullif(" + sumOf("n") + ", 0)",
		unitIs + "f.name = 'agent'", "ms"},
	{"asks", "Asks per investigation ended", "Questions, plans and runner asks put to a person, over the investigations that ended (answered, unanswered or stopped).", "asks", "''",
		"coalesce(" + sumOf("n") + " filter (where f.name = 'ask'), 0) / nullif(" + sumOf("n") + " filter (where f.name = 'answer'), 0)", unitIs + "f.name in ('ask', 'answer')", "num"},
	{"parked", "Time parked on a person", "The asks' waited_ms, added up.", "parked", "''", sumOf("waited_ms"), unitIs + "f.name = 'ask'", "ms"},
	{"turns", "Mayor turns per answer", "Mean Mayor turns of an answered investigation.", "turns", "''", sumOf("turns") + " / nullif(" + sumOf("n") + ", 0)", unitIs + answered, "num"},
	{"rounds", "Rounds per answer", "Mean judge round an investigation was answered at (0: answered by the done: rule after the first agents).", "rounds", "''",
		sumOf("round") + " / nullif(" + sumOf("n") + ", 0)", unitIs + answered, "num"},
	{"findings", "Findings per probe run", "Findings a watch script's output gave, per run (tick or trial).", "findings", "''", sumOf("findings") + " / nullif(" + sumOf("n") + ", 0)",
		unitIs + "f.name = 'cases'", "num"},
	{"opened", "Cases opened by watch runs", "New Cases from a watch run's findings.", "Cases", "''", "coalesce(" + sumOf("new") + ", 0)",
		unitIs + "f.name = 'cases'", "int"},
	{"closed-by", "Answers by the done: rule and by a judge turn", "Share of the answered investigations, by what closed them.", "", "coalesce(" + lbl("by") + ", '-')",
		"100 * " + sumOf("n") + " / sum(" + sumOf("n") + ")" + perPeriodOf, unitIs + answered, "pct"},
	{"first-round", "First-round answers, with a playbook and without", "Share of answered investigations answered at round 0 or 1, by whether the Mayor planned from a playbook.", "",
		"coalesce(" + lbl("playbook") + ", '-')", "100 * coalesce(" + sumOf("first_round") + ", 0) / " + sumOf("n"), unitIs + answered, "pct"},
	{"fail-profile", "Failures by role", "Agent runs that failed, by profile.", "", "coalesce(" + lbl("profile") + ", '-')", sumOf("n"), unitIs + "f.name = 'agent' and " + lbl("outcome") + " = 'failed'", "int"},
	{"deadline-profile", "Deadlines by role", "Agent runs ended by their deadline, by profile.", "", "coalesce(" + lbl("profile") + ", '-')", sumOf("n"),
		unitIs + "f.name = 'agent' and " + lbl("reason") + " = 'deadline'", "int"},
	{"retry-profile", "Retries by role", "Agent runs that were a step's second or later attempt, by profile.", "", "coalesce(" + lbl("profile") + ", '-')", "coalesce(" + sumOf("retried") + ", 0)",
		unitIs + "f.name = 'agent'", "int"},
	{"fail-runner", "Failures by runner", "Agent runs and watch scripts that failed, by the runner (DBOS executor) that ran them.", "", "coalesce(" + lbl("runner") + ", '-')", sumOf("n"),
		unitIs + "f.name in ('agent', 'script') and " + lbl("outcome") + " = 'failed'", "int"},
	{"deadline-runner", "Deadlines by runner", "Agent runs ended by their deadline, by runner.", "", "coalesce(" + lbl("runner") + ", '-')", sumOf("n"),
		unitIs + "f.name = 'agent' and " + lbl("reason") + " = 'deadline'", "int"},
	{"retry-runner", "Retries by runner", "Agent runs that were a second or later attempt, by runner.", "", "coalesce(" + lbl("runner") + ", '-')", "coalesce(" + sumOf("retried") + ", 0)",
		unitIs + "f.name = 'agent'", "int"},
	{"fires", "Schedule fires", "Fires of watch and job schedules, started or skipped (town stopped, job not active).", "", "coalesce(" + lbl("outcome") + ", '-')", sumOf("n"), unitIs + "f.name = 'fire'", "int"},
	{"late", "Late fires", "Fires that started more than one minute (late_ms over 60 000) after their cron time.", "late", "''", "coalesce(" + sumOf("late") + ", 0)", unitIs + "f.name = 'fire'", "int"},
	{"controls", "Controls used", "Commands that steered the runtime, by name.", "", "f.name", sumOf("n"), "f.labels->>'kind' = 'control' and f.name in ('stop', 'reinvestigate', 'fire', 'pause', 'resume')", "int"},
}

// trendsLeft are the figures asked for that the records cannot give honestly.
var trendsLeft = []client.TrendLeft{
	{Figure: "Time from signal to answer", Needs: "No record holds it: a day's totals keep no Case, so pairing intake's record with the answer's would change at a roll-up. Needs a measure on the answer record: the time since the signal that started the work."},
	{Figure: "Refused plans", Needs: "A plan the checks refuse leaves the judge record's outcome at plan. Needs an outcome (refused) on the judge record, or a unit for the plan check."},
	{Figure: "Failures, deadlines and retries by connection", Needs: "No record names the connection a step used (the later record counts them only). Needs a connection label on the agent record."},
	{Figure: "Missed schedule fires", Needs: "A fire leaves a record only when it fires. Needs the schedule's cron and when it was active (approved, paused, resumed, the town stopped) as records."},
	{Figure: "Cases opened by an alert, the overseer, the Mayor or the Doctor", Needs: "An alert's intake record does not say whether it opened the Case or fed it; the others open Cases outside a unit. Needs a label on intake's record and a record when a Case opens."},
	{Figure: "Asks per Case", Needs: "Shown per investigation ended: a count of distinct Cases does not survive a day's totals. Needs nothing more if per investigation will do."},
	{Figure: "Workflow errors by role and runner", Needs: "Failures by role and by runner count agent runs whose outcome is failed, not workflows that ended in an error: DBOS and the Engine tab hold those. Needs a record when a workflow ends in an error."},
}

// trendAspects name the side of the town each figure shows (the name, then its figures' keys), in
// the order the tab lists them.
var trendAspects = [][]string{
	{"Cost", "cost-answer", "cost-profile", "cost-model", "cost-watch"},
	{"Speed", "queue-wait", "run-profile"},
	{"Your time", "asks", "parked"},
	{"Judgement", "turns", "rounds", "closed-by", "first-round"},
	{"Watches", "findings", "opened"},
	{"Reliability", "fail-profile", "deadline-profile", "retry-profile", "fail-runner", "deadline-runner", "retry-runner"},
	{"Schedules and controls", "fires", "late", "controls"},
}

func (t trend) aspect() string {
	for _, a := range trendAspects {
		if slices.Contains(a[1:], t.key) {
			return a[0]
		}
	}
	return "Other"
}

// chart is bars for a figure whose columns add up to a whole (money, counts, shares of one total)
// and lines for the rest (means and rates, which do not add).
func (t trend) chart() string {
	if t.form == "usd" || t.form == "int" || t.key == "closed-by" {
		return "bars"
	}
	return "lines"
}

// SQL is the figure's one statement: by, the period's start, the column and the number.
func (t trend) SQL() string {
	return "with facts as (" + flow.TelemetryFacts(trendSince) + "),\n" + trendPeriods + "\nselect p.by, p.s, " + t.grp + " as grp, " + t.val +
		" as value\nfrom periods p join facts f on f.day >= p.s and f.day < p.e\nwhere " + t.where + "\ngroup by 1, 2, 3 order by 1, 2, 3"
}

// trendCell writes a figure's number as the tab shows it; "-" for none.
func trendCell(form string, v *float64) string {
	if v == nil {
		return "-"
	}
	switch form {
	case "usd":
		return fmt.Sprintf("$%.2f", *v)
	case "ms":
		d := time.Duration(*v) * time.Millisecond
		if d >= time.Second {
			d = d.Round(time.Second)
		}
		return d.String()
	case "pct":
		return fmt.Sprintf("%.0f%%", *v)
	case "int":
		return fmt.Sprintf("%.0f", *v)
	}
	return fmt.Sprintf("%.2f", *v)
}

// Trends is the Trends tab, every figure read in one snapshot (one now()).
func (s *Server) Trends(ctx context.Context) (client.Trends, error) {
	out := client.Trends{Figures: []client.TrendFigure{}, Left: trendsLeft}
	err := pgx.BeginTxFunc(ctx, s.Pool, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly}, func(tx pgx.Tx) error {
		type period struct {
			by string
			s  time.Time
		}
		var ps []period
		rows, err := tx.Query(ctx, "with "+trendPeriods+" select by, s from periods order by s desc")
		if err != nil {
			return err
		}
		for rows.Next() {
			var p period
			if err := rows.Scan(&p.by, &p.s); err != nil {
				return err
			}
			ps = append(ps, p)
		}
		if err := rows.Err(); err != nil {
			return err
		}
		for _, t := range trends {
			cells, nums := map[string]string{}, map[string]*float64{}
			var cols []string
			rows, err := tx.Query(ctx, t.SQL())
			if err != nil {
				return fmt.Errorf("%s: %w", t.key, err)
			}
			for rows.Next() {
				var by, grp string
				var at time.Time
				var v *float64
				if err := rows.Scan(&by, &at, &grp, &v); err != nil {
					return err
				}
				k := by + at.UTC().Format(time.DateOnly) + "\x00" + grp
				cells[k], nums[k] = trendCell(t.form, v), v
				if !slices.Contains(cols, grp) {
					cols = append(cols, grp)
				}
			}
			if err := rows.Err(); err != nil {
				return err
			}
			slices.Sort(cols)
			if t.grp == "''" {
				cols = []string{""}
			}
			f := client.TrendFigure{Key: t.key, Title: t.title, About: t.about, Aspect: t.aspect(), Form: t.form, Chart: t.chart(), SQL: t.SQL(), Cols: cols, Days: []client.TrendRow{}, Weeks: []client.TrendRow{}}
			for _, p := range ps {
				r := client.TrendRow{From: p.s.UTC().Format(time.DateOnly)}
				for _, c := range cols {
					r.Cells = append(r.Cells, cmp.Or(cells[p.by+r.From+"\x00"+c], "-"))
					r.Nums = append(r.Nums, nums[p.by+r.From+"\x00"+c])
				}
				if p.by == "day" {
					f.Days = append(f.Days, r)
				} else {
					f.Weeks = append(f.Weeks, r)
				}
			}
			if t.grp == "''" {
				f.Cols = []string{t.head}
			}
			out.Figures = append(out.Figures, f)
		}
		return nil
	})
	return out, err
}
