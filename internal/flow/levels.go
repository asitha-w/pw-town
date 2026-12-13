package flow

// Earned levels (docs/design/levels.md): what a Work may change is computed from the record, per
// playbook and version, every time it is needed, and never stored where an agent can write it. A
// change above the level goes to the overseer as a question of leave for that one command.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/dbos-inc/dbos-transact-golang/dbos"
	"github.com/jackc/pgx/v5"

	"github.com/asitha-w/pw-town/internal/api/client"
	"github.com/asitha-w/pw-town/internal/know"
	"github.com/asitha-w/pw-town/internal/town"
)

// Rank is a level's place, look 0, propose 1, finish 2; -1 for any other word.
func Rank(level string) int { return slices.Index(town.Levels, level) }

// Standing is the level a playbook's version has earned and why. version "" is the current one.
// Unreviewed, or a version that is no longer current, is look. Else the outcomes on the version
// are walked in time order from propose: finish after cfg.Levels.FinishAfter good ones in a row,
// a miss one level down, and from look one good outcome back to propose; each move starts the
// count over. A good outcome is a Work on the version, not sent back before it ended, that ended
// verified (its change landed and was proven), or ended answered closed by the overseer's done
// having changed nothing: pw again after its end is a miss at that time, and leaves the good it
// counted when it ended (one miss, one level). A Work that changed something and was not verified, and one that changed
// nothing, count neither way. A miss is pw again on one (its control record names the playbook
// and version) or a record of kind miss: a pull request closed unmerged, a landed change with no
// proof, a finding back after a verified end (docs/design/following-through.md).
func Standing(ctx context.Context, q know.DB, cfg *town.Config, playbook, version string) (client.Level, error) {
	lv := client.Level{Playbook: playbook, Level: "look", Need: cfg.Levels.FinishAfter}
	if playbook == "" {
		lv.Why = "no playbook: a Work with none is at look"
		return lv, nil
	}
	var state string
	var fields map[string]any
	err := q.QueryRow(ctx, `select title, coalesce(state, ''), fields from knowledge.nodes where id = $1 and type = 'playbook'`, playbook).Scan(&lv.Title, &state, &fields)
	if errors.Is(err, pgx.ErrNoRows) {
		lv.Why = "the playbook is gone"
		return lv, nil
	} else if err != nil {
		return lv, err
	}
	cur := know.PlaybookVersion(lv.Title, state, fields)
	lv.Version = cmpStr(version, cur)
	if lv.ReviewedAt, err = know.ReviewedAt(ctx, q, playbook, lv.Version); err != nil {
		return lv, err
	}
	lv.Reviewed = lv.ReviewedAt != nil && lv.Version == cur
	rows, err := q.Query(ctx, `select at, false from town.record w where kind = $1 and labels->>'playbook' = $2 and labels->>'version' = $3
			and not exists (select 1 from town.record m where m.kind = $4 and m.name = 'again' and m.work = w.work and m.labels->>'outcome' = 'done' and m.at < w.at)
			and (labels->>'outcome' = 'verified' or labels->>'outcome' = 'answered' and labels->>'closed' = 'done'
				and not exists (`+strings.Replace(changed, "$1", "w.work", 1)+`))
		union all select at, true from town.record where (kind = $4 and name = 'again' and labels->>'outcome' = 'done' or kind = $5)
			and labels->>'playbook' = $2 and labels->>'version' = $3
		order by 1`, RecordWork, playbook, lv.Version, RecordControl, RecordMiss)
	if err != nil {
		return lv, err
	}
	level := 1
	var at time.Time
	var miss bool
	if _, err := pgx.ForEachRow(rows, []any{&at, &miss}, func() error {
		switch {
		case miss:
			t := at
			level, lv.Good, lv.Misses, lv.LastMiss = max(level-1, 0), 0, lv.Misses+1, &t
		case level == 0:
			level = 1
		default:
			if lv.Good++; level == 1 && lv.Good >= lv.Need {
				level = 2
			}
		}
		return nil
	}); err != nil {
		return lv, err
	}
	switch {
	case lv.Version != cur:
		lv.Why = fmt.Sprintf("version %s is no longer the playbook's (now %s): a changed playbook starts over", lv.Version, cur)
		return lv, nil
	case !lv.Reviewed:
		lv.Why = "not reviewed: the overseer marks this version reviewed (pw know set " + playbook + " reviewed=true) after reading it"
		return lv, nil
	}
	lv.Level = town.Levels[level]
	lv.Why = fmt.Sprintf("reviewed %s; %d good of %d needed for finish since %s", when(lv.ReviewedAt), lv.Good, lv.Need,
		map[bool]string{true: "the last miss " + when(lv.LastMiss), false: "the version began (no miss)"}[lv.LastMiss != nil])
	return lv, nil
}

func when(t *time.Time) string {
	if t == nil {
		return "(when not recorded)"
	}
	return t.UTC().Format("2006-01-02 15:04Z")
}

func cmpStr(a, b string) string {
	if a != "" {
		return a
	}
	return b
}

// ranOn is the playbook and version a Work ran on: a live one's row, else its record.
func ranOn(ctx context.Context, q know.DB, work string) (string, string) {
	var pb, v string
	if q.QueryRow(ctx, `select coalesce(state->'playbook'->>'id', ''), coalesce(state->'playbook'->>'version', '') from town.work where id = $1`,
		work).Scan(&pb, &v) != nil {
		q.QueryRow(ctx, `select coalesce(labels->>'playbook', ''), coalesce(labels->>'version', '') from town.record where kind = $1 and work = $2`,
			RecordWork, work).Scan(&pb, &v)
	}
	return pb, v
}

// RanOn is ranOn for the control record of pw again: what the miss counts against.
func (c *Core) RanOn(ctx context.Context, work string) (string, string) {
	return ranOn(ctx, c.Pool, work)
}

// workLevel is a Work's level for a change.
func (c *Core) workLevel(ctx context.Context, work string) (client.Level, error) {
	pb, v := ranOn(ctx, c.Pool, work)
	lv, err := Standing(ctx, c.Pool, c.Town, pb, v)
	if err == nil && pb == "" { // a playbook that is only help says why its level is not used
		c.Pool.QueryRow(ctx, `select coalesce(state->'playbook'->>'why', $2) from town.work where id = $1`, work, lv.Why).Scan(&lv.Why)
	}
	return lv, err
}

// useLeave takes the overseer's leave for exactly this command, through this connection, in this
// folder, and uses it up: a leave carries one call. It returns the leave's item and what it covers,
// which the runner checks before it runs (none: no leave). One statement, rechecked on the row, so
// two calls never share a leave. A leave given before leave covered files is not used.
func (c *Core) useLeave(ctx context.Context, in CallIn, connection string) (string, []Cover, error) {
	argv, _ := json.Marshal(in.Argv)
	var item string
	var covers []Cover
	err := c.Pool.QueryRow(ctx, `with l as (select e.l, e.i - 1 as at from town.work w, jsonb_array_elements(coalesce(w.state->'leave', '[]'))
			with ordinality e(l, i) where w.id = $1 and e.l->>'connection' = $2 and e.l->'argv' = $3::jsonb
			and coalesce(e.l->>'folder', '') = $4 and jsonb_typeof(e.l->'covers') = 'array' limit 1)
		update town.work w set state = jsonb_set(w.state, '{leave}', (w.state->'leave') - l.at::int) from l
		where w.id = $1 and w.state->'leave'->(l.at::int) = l.l returning l.l->>'item', l.l->'covers'`,
		in.Work, connection, argv, in.Folder).Scan(&item, &covers)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", nil, nil
	}
	return item, append([]Cover{}, covers...), err
}

// leaveAsk is a refused change as the overseer is asked about it; Err when the call is not one
// this Work may ask leave for.
type leaveAsk struct {
	Command, Connection, Needs, Level, Why, Reason, Err string
	Covers                                              []Cover
}

func (c *Core) readLeave(ctx context.Context, work, call string) (leaveAsk, error) {
	var a leaveAsk
	var argv []string
	var lv client.Level
	var measured bool
	err := c.Pool.QueryRow(ctx, `select labels->>'connection', labels->>'needs', body->>'tool', body->'argv', coalesce(body->>'reason', ''),
		coalesce(body->'level', '{}'), coalesce(body->'covers', '[]'), jsonb_typeof(body->'covers') = 'array' from town.record
		where kind = $1 and labels->>'call' = $2 and work = $3 and labels->>'refused' = 'yes'
		and labels->>'needs' in ('propose', 'finish')`, RecordCall, call, work).Scan(&a.Connection, &a.Needs, &a.Command, &argv, &a.Reason, &lv, &a.Covers, &measured)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		a.Err = call + " is not a change of this Work refused for its level: ask leave only for such a call, by its id"
		return a, nil
	case err == nil && !measured:
		a.Err = "the runner could not read what " + call + " acts on, so no leave can cover it: run the command again, and ask leave for the new call"
		return a, nil
	}
	for _, w := range argv {
		if w == "" || strings.ContainsAny(w, " \t\n'\"") {
			w = fmt.Sprintf("%q", w)
		}
		a.Command += " " + w
	}
	a.Level, a.Why = lv.Level, lv.Why
	return a, err
}

// askLeave puts a worker's refused change to the overseer (pw question --leave), without a Mayor
// turn, and the step goes on either way, told which.
func (w *works) askLeave(step, call string) error {
	from, told, err := w.leave(call, w.parks[step].Question)
	if err != nil {
		return err
	}
	return w.resume(step, from, told)
}

// leave asks the overseer leave for a refused change of the Work. Yes goes onto the Work's state
// (leave), where the broker finds it for that one command through that one connection; no, silence
// or the finding going leave it refused, whatever hitl.on_question_timeout says. It returns who
// answered and what the agent that goes on is told.
func (w *works) leave(call, why string) (string, string, error) {
	a, err := dbos.RunAsStep(w.ctx, func(ctx context.Context) (leaveAsk, error) { return w.c.readLeave(ctx, w.work, call) },
		dbos.WithStepName("leave:"+call))
	if err != nil || a.Err != "" {
		return "town", a.Err, err
	}
	covers := "It names no file in the agent's folder."
	if len(a.Covers) > 0 {
		covers = "It runs on exactly these, as they were when it was refused (a file by its sha256):"
	}
	for _, cv := range a.Covers {
		covers += fmt.Sprintf("\n  %s  %.16s", cv.Name, cv.Sha)
		if cv.Text != "" {
			covers += "\n    | " + strings.ReplaceAll(strings.TrimRight(cv.Text, "\n"), "\n", "\n    | ")
		}
	}
	q := fmt.Sprintf("An agent of this Work asks leave for one change it may not make on its own record:\n\n  %s\n\n%s\n\n"+
		"through %s, where a change counts as %s. This Work is at %s: %s.\nWhy, in the agent's words: %s\n\n"+
		"Reply yes to let this Work run exactly this command once, on exactly these, or no. No reply is no.",
		strings.TrimSpace(a.Command), covers, a.Connection, a.Needs, a.Level, a.Why, why)
	r, timedOut, err := w.ask("leave", q, []string{"yes", "no"}, w.set.QuestionTimeout)
	if err != nil {
		return "", "", err
	}
	if timedOut || r.From != FromOverseer || r.Text != "yes" {
		why := map[bool]string{true: "no reply in time, which is no", false: "the overseer said no"}[timedOut]
		if r.From == FromNews {
			why = "the finding went"
		}
		return "town", "No leave (" + why + "): do not make this change. Say in your result what you would have changed and why, so the overseer can make it.", nil
	}
	if _, err := dbos.RunAsStep(w.ctx, func(ctx context.Context) (bool, error) {
		_, err := w.c.Pool.Exec(ctx, `update town.work w set state = jsonb_set(w.state, '{leave}', coalesce(w.state->'leave', '[]') ||
			jsonb_build_array(jsonb_build_object('call', $2::text, 'item', $3::text, 'connection', r.labels->>'connection',
			'argv', jsonb_build_array(r.body->>'tool') || (r.body->'argv'), 'folder', coalesce(r.body->>'folder', ''),
			'covers', r.body->'covers', 'at', now())))
			from town.record r where w.id = $1 and r.kind = $4 and r.labels->>'call' = $2`, w.work, call, r.Item, RecordCall)
		return true, err
	}, dbos.WithStepName("leave-given:"+call)); err != nil {
		return "", "", err
	}
	return "overseer", "Leave given (" + r.Item + "): run exactly the same command again, once, in the same folder, with the same files and " +
		"commits; the broker carries it for this Work only. Do not change it, not even an option or a file: anything else needs leave of its own.", nil
}
