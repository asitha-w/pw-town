package api

// GET /v1/investigations/{id}: the work log of one investigation (pw work log), read from the
// tables that hold each part and from town.record, in time order. Nothing here is written twice.

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/asitha-w/pw-town/internal/api/client"
	"github.com/asitha-w/pw-town/internal/flow"
	"github.com/asitha-w/pw-town/internal/runes"
)

// WorkEntry and WorkLog are the wire types (package client).
type (
	WorkEntry = client.WorkEntry
	WorkLog   = client.WorkLog
)

func (s *Server) investigationGet(w http.ResponseWriter, r *http.Request) {
	l, err := s.workLog(r.Context(), r.PathValue("id"))
	if err != nil {
		fail(w, http.StatusNotFound, err.Error())
		return
	}
	s.reply(w, r, http.StatusOK, l)
}

func (s *Server) workLog(ctx context.Context, id string) (WorkLog, error) {
	l := WorkLog{ID: id, Entries: []WorkEntry{}}
	var created time.Time
	var closed *time.Time
	var route, reason, answeredBy *string
	var startedBy string
	err := s.Pool.QueryRow(ctx, `select thread_id, goal, outcome, answer, rounds, created_at, closed_at, route, stop_reason,
		answered_by, started_by from town.investigations where id = $1`, id).Scan(&l.Thread, &l.Goal, &l.Outcome, &l.Answer, &l.Rounds,
		&created, &closed, &route, &reason, &answeredBy, &startedBy)
	if err != nil {
		return l, fmt.Errorf("no investigation %s", id)
	}
	add := func(e WorkEntry) { l.Entries = append(l.Entries, e) }
	add(WorkEntry{At: created, Kind: "start", Ref: id, By: startedBy, Text: fmt.Sprintf("goal: %s; route %s", l.Goal, str(route))})
	var nodes, dropped []string // the knowledge nodes it concerns, and ids with no node
	s.Pool.QueryRow(ctx, `select i.nodes, coalesce((select array_agg(x) from jsonb_array_elements_text(t.details->'nodes_dropped'->i.id) x), '{}')
		from town.investigations i join town.threads t on t.id = i.thread_id where i.id = $1`, id).Scan(&nodes, &dropped)
	if len(nodes)+len(dropped) > 0 {
		add(WorkEntry{At: created, Kind: "knowledge", Ref: id, By: "core", Text: fmt.Sprintf("nodes: %s; dropped (no such node): %s",
			strings.Join(nodes, ", "), strings.Join(dropped, ", "))})
	}
	q := func(sql string, scan func(func(...any) error) error) error {
		rows, err := s.Pool.Query(ctx, sql, id)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			if err := scan(rows.Scan); err != nil {
				return err
			}
		}
		return rows.Err()
	}
	err = q(`select version, written_by, created_at, body from town.plans where investigation = $1`, func(scan func(...any) error) error {
		var v int
		var by string
		var at time.Time
		var body json.RawMessage
		var d struct {
			Steps []struct{ ID, Do string } `json:"steps"`
		}
		err := scan(&v, &by, &at, &body)
		json.Unmarshal(body, &d)
		var ids []string
		for _, st := range d.Steps {
			ids = append(ids, st.ID+" ("+st.Do+")")
		}
		add(WorkEntry{At: at, Kind: "plan", Ref: fmt.Sprintf("v%d", v), By: by, Text: "steps " + strings.Join(ids, ", ")})
		return err
	})
	if err == nil {
		err = q(`select t.id, coalesce(t.profile, ''), t.state, coalesce(t.fail_reason, ''), coalesce(t.result::text, ''), t.started_at,
			`+flow.Spent(`run = t.id`)+` from town.tasks t where t.investigation = $1`,
			func(scan func(...any) error) error {
				var e WorkEntry
				var profile, state, why, res string
				err := scan(&e.Ref, &profile, &state, &why, &res, &e.At, &e.USD)
				e.Kind, e.By = "step", profile
				e.Text = state + " " + why
				if f := oneLine(res); f != "" {
					e.Text = state + ": " + f
				}
				l.CostUSD += e.USD
				add(e)
				return err
			})
	}
	if err == nil {
		err = q(`select coalesce(c.labels->>'call', ''), c.run, coalesce(c.body->>'tool', c.labels->>'tool'), coalesce(c.body->'argv', '[]'),
			case when c.labels->>'refused' = 'yes' then 'refused' else 'allowed' end, coalesce(c.body->>'rule', ''), (c.body->>'exit_code')::int, c.at
			from town.record c where c.kind = '`+flow.RecordCall+`' and (c.run in (select id from town.tasks where investigation = $1) or c.run like $1 || '.%')`,
			func(scan func(...any) error) error {
				var e WorkEntry
				var tool, decision, rule string
				var argv []string
				var exit *int
				err := scan(&e.Ref, &e.By, &tool, &argv, &decision, &rule, &exit, &e.At)
				e.Kind = "call" // what the command said is shown masked, as a shown prompt is
				e.Text = masked(strings.TrimSpace(fmt.Sprintf("%s %s: %s %s", tool, strings.Join(argv, " "), decision, rule)))
				if exit != nil {
					e.Text += fmt.Sprintf(" (exit %d)", *exit)
				}
				add(e)
				return err
			})
	}
	if err == nil {
		err = q(`select id, kind, title, author, state, created_at, reply, replied_by, replied_at from town.inbox where subject = 'inv:' || $1
			or subject like 'task:' || $1 || '.%' or wait_key like $1 || ':%'`, func(scan func(...any) error) error {
			var e WorkEntry
			var kind, state string
			var reply, by *string
			var at *time.Time
			err := scan(&e.Ref, &kind, &e.Text, &e.By, &state, &e.At, &reply, &by, &at)
			e.Kind, e.Text = "inbox", e.Text+" ("+kind+", "+state+")"
			add(e)
			if at != nil {
				add(WorkEntry{At: *at, Kind: "reply", Ref: e.Ref, By: str(by), Text: runes.Cut(str(reply), 300, "…")})
			}
			return err
		})
	}
	if err != nil {
		return l, err
	}
	if closed != nil {
		text := str(l.Outcome) + " " + str(reason)
		if l.Answer != nil {
			text = str(l.Outcome) + ": " + runes.Cut(*l.Answer, 300, "…")
		}
		add(WorkEntry{At: *closed, Kind: "end", Ref: id, By: str(answeredBy), Text: strings.TrimSpace(text)})
	}
	slices.SortStableFunc(l.Entries, func(a, b WorkEntry) int { return a.At.Compare(b.At) })
	return l, nil
}

func str(p *string) string {
	if p == nil {
		return ""
	}
	return *p
}

// oneLine is a step's finding, a plan turn's goal or a verdict, for one line of the log.
func oneLine(res string) string {
	var x struct {
		Finding, Verdict, Answer string
		Plan                     *struct{ Goal string }
	}
	if json.Unmarshal([]byte(res), &x) != nil {
		return ""
	}
	switch {
	case x.Finding != "":
		return runes.Cut(x.Finding, 300, "…")
	case x.Plan != nil:
		return "plan: " + runes.Cut(x.Plan.Goal, 200, "…")
	case x.Verdict != "":
		return "verdict " + x.Verdict + " " + runes.Cut(x.Answer, 300, "…")
	}
	return ""
}
