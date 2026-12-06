package api

import (
	"context"
	"fmt"
	"strings"

	"github.com/asitha-w/pw-town/internal/api/client"
	"github.com/asitha-w/pw-town/internal/flow"
	"github.com/asitha-w/pw-town/internal/inbox"
)

// CasePage is what the View's Case page shows: the Case, its run trace, the work logs of its last
// five investigations (newest first), its inbox rows and, for a watch's own Case, its runs.
func (s *Server) CasePage(ctx context.Context, id string) (client.CasePage, error) {
	var p client.CasePage
	t := &p.Case
	err := s.Pool.QueryRow(ctx, `select id, title, case when gone_at is null then 'live' else 'gone' end, seen_at is not null or standing, work,
		coalesce(watch, ''), key, coalesce(summary, ''), findings, grouped, first_seen_at, coalesce(investigation, ''), standing,
		coalesce(answer, ''), coalesce(answered_by, '') from town.cases where id = $1`, id).
		Scan(&t.ID, &t.Title, &t.State, &t.Seen, &t.Work, &t.Watch, &t.Key, &t.Summary, &t.Findings, &t.Grouped, &t.Opened, &t.Investigation, &t.Standing,
			&p.Answer, &p.AnsweredBy)
	if err != nil {
		return p, fmt.Errorf("no case %s", id)
	}
	ids, err := collect[struct{ ID string }](ctx, s, `select id from town.investigations where case_id = $1 order by created_at desc limit 5`, id)
	if err != nil {
		return p, err
	}
	for _, x := range ids {
		l, err := s.workLog(ctx, x.ID)
		if err != nil {
			return p, err
		}
		p.Investigations = append(p.Investigations, l)
	}
	if name, ok := strings.CutPrefix(t.Key, flow.WatchCaseKey); ok {
		if p.Runs, err = s.watchRuns(ctx, name); err != nil {
			return p, err
		}
	}
	if p.Trace, err = s.trace(ctx, id); err != nil {
		return p, err
	}
	rows, err := inbox.List(ctx, inbox.Pgx(s.Pool), inbox.Filter{All: true, Case: id})
	for _, r := range rows {
		p.Inbox = append(p.Inbox, client.InboxLine{ID: r.ID, Kind: r.Kind, State: r.State, Title: r.Title, Body: r.Body, Author: r.Author,
			Command: r.Command, At: r.CreatedAt, Reply: str(r.Reply), RepliedBy: str(r.RepliedBy)})
	}
	return p, err
}

// watchRuns is the runs a watch's history keeps, newest first.
func (s *Server) watchRuns(ctx context.Context, name string) ([]client.WatchRun, error) {
	return collect[client.WatchRun](ctx, s, `select id, kind, at, ok, findings, opened, resolved, coalesce(error, ''), coalesce(output, '')
		from town.watch_runs where name = $1 order by at desc`, name)
}
