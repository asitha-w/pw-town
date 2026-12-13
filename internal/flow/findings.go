package flow

// What a watch run's output does: a trial is recorded and, when it went well, its version is
// proposed to the overseer; a tick is recorded, moves the watch's backoff, starts a Work for each
// new finding and tells each Work of the watch whether its finding is still there or gone. A watch
// whose output is knowledge writes its lines instead.

import (
	"cmp"
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/dbos-inc/dbos-transact-golang/dbos"
	"github.com/jackc/pgx/v5"

	"github.com/asitha-w/pw-town/internal/api/client"
	"github.com/asitha-w/pw-town/internal/know"
	"github.com/asitha-w/pw-town/internal/runes"
	"github.com/asitha-w/pw-town/internal/town"
	"github.com/asitha-w/pw-town/internal/watch"
)

// newID is 6 lowercase Crockford base32 characters from crypto/rand: what tells apart two
// workflows started for the same thing.
func newID() string {
	const crockford = "0123456789abcdefghjkmnpqrstvwxyz"
	b := make([]byte, 6)
	rand.Read(b)
	for i := range b {
		b[i] = crockford[int(b[i])%32]
	}
	return string(b)
}

// worksOf is what a tick does to Works: the ones it starts, the news it sends, and the findings it
// found settled.
type worksOf struct {
	Started []string
	News    map[string]News // Work id → news
	Settled int
}

// apply turns a run's output into records, Works and news, as the unit findings.
func (c *Core) apply(w *run, in ApplyIn) error {
	ctx := w.ctx
	var res ApplyOut
	var findings []watch.Finding
	var lines []client.KnowLine
	s, err := watch.Parse(in.Body)
	if err == nil {
		switch {
		case in.Out.Error != "":
			err = errors.New(in.Out.Error)
		case s.Output == "knowledge":
			lines, err = s.KnowLines([]byte(in.Out.Output), in.Out.ExitCode)
		default:
			findings, err = s.Findings([]byte(in.Out.Output), in.Out.ExitCode)
		}
	}
	res.OK, res.Findings = err == nil, len(findings)+len(lines)
	if err == nil && len(lines) > 0 && in.Kind != "trial" {
		// output: knowledge: the run's lines in one transaction of their own, before the run is
		// recorded; a refused line fails the run and writes nothing of it
		var why string
		if serr := w.unit(Unit{Name: UnitKnow}, func(rec *Rec) error {
			var err error
			why, err = dbos.RunAsStep(ctx, func(sctx context.Context) (string, error) {
				who := know.Who{Writer: "producer:" + in.Name, Via: "watch", Run: in.Run}
				err := c.Know.Write(sctx, c.Pool, who, fmt.Sprintf("%s: %d line(s)", in.Name, len(lines)), func(tx pgx.Tx) error {
					return know.Apply(sctx, tx, who.Writer, in.Run, lines)
				})
				if err != nil {
					return err.Error(), nil
				}
				return "", nil
			}, dbos.WithStepName("knowledge"))
			rec.Labels["know"], rec.Labels["outcome"], rec.Measures["lines"] = "write", map[bool]string{true: "ok", false: "refused"}[why == ""], float64(len(lines))
			return err
		}); serr != nil {
			return serr
		}
		if why != "" {
			res.OK, err = false, errors.New("knowledge: "+why)
		}
	}
	if err != nil {
		res.Error = runes.Cut(err.Error()+tail(in.Out.Stderr), 2000, "")
	}
	err = w.unit(Unit{Name: UnitFindings}, func(rec *Rec) error {
		var ws worksOf
		var err error
		if in.Kind == "tick" && res.OK && in.Out.Waiting == "" && s.Output == "works" {
			if ws, err = dbos.RunAsStep(ctx, func(sctx context.Context) (worksOf, error) { return c.findingWorks(sctx, in.Name, s, findings) },
				dbos.WithStepName("works")); err != nil {
				return err
			}
			res.Works, res.New, res.Settled = ws.Started, len(ws.Started), ws.Settled
			for id, n := range ws.News {
				n.Run = in.Run
				if err := SendNews(ctx, id, n); err != nil {
					return err
				}
				res.Refreshed += map[bool]int{true: 1}[n.State == NewsStill]
				res.Resolved += map[bool]int{true: 1}[n.State == NewsGone]
			}
		}
		if _, err := dbos.RunAsTransaction(ctx, c.F.DS, func(tctx context.Context, tx dbos.Tx) (bool, error) {
			return true, c.recordTick(tctx, tx, in, s, res)
		}, dbos.WithStepName("apply")); err != nil {
			return err
		}
		if in.Kind == "trial" && res.OK {
			_, err = dbos.RunAsStep(ctx, func(sctx context.Context) (bool, error) {
				var proposed bool
				c.Pool.QueryRow(sctx, `select state = 'proposed' from town.defs where kind = 'watch' and name = $1 and version = $2`, in.Name, in.Version).Scan(&proposed)
				if !proposed { // a failed trial asks nobody: the Mayor fixes the script first
					return false, nil
				}
				return true, c.Propose(ProposalIn{Kind: "watch", Name: in.Name, Version: in.Version, Question: approvalBody(in.Name, s, res, in.Out.Output)})
			}, dbos.WithStepName("propose"))
		}
		rec.Labels["run"], rec.Labels["outcome"] = in.Kind, outcome(res.OK, in.Out.Waiting)
		for k, v := range map[string]int{"findings": res.Findings, "new": res.New, "refreshed": res.Refreshed, "resolved": res.Resolved, "settled": res.Settled} {
			rec.Measures[k] = float64(v)
		}
		return err
	})
	if err == nil && c.Hook != nil {
		c.Hook("applied")
	}
	return err
}

// recordTick records a run and, for a tick that ran, moves the watch's backoff: it lives on the
// version that ran, so a newly approved one starts clean. A run that waited on a connection did
// not run its script: the watch is not failing, so its backoff does not move.
func (c *Core) recordTick(ctx context.Context, tx dbos.Tx, in ApplyIn, s *watch.Spec, res ApplyOut) error {
	if err := recordRun(ctx, tx, in, res); err != nil || in.Kind == "trial" || in.Out.Waiting != "" {
		return err
	}
	every, failures := time.Minute, 0
	if s != nil {
		every = s.Every
	}
	if err := tx.QueryRow(ctx, `select coalesce((live->>'failures')::int, 0) from town.defs where kind = 'watch' and name = $1
		and version = $2`, in.Name, in.Version).Scan(&failures); err != nil {
		return err
	}
	if failures++; res.OK {
		failures = 0
	}
	_, err := tx.Exec(ctx, `update town.defs set live = (live - 'until') || jsonb_build_object('failures', $3::int, 'delay_s', $4::int)
		|| case when $4 > 0 then jsonb_build_object('until', now() + make_interval(secs => $4)) else '{}' end
		where kind = 'watch' and name = $1 and version = $2`, in.Name, in.Version, failures, int(Backoff(every, failures)/time.Second))
	return err
}

// findingWorks starts a Work for each new finding and says, of each Work of the watch, whether its
// finding is still there or gone (watch.Plan, on the watch's live Works). A run
// with more new keys than findings.flood starts one Work that stands for them all.
func (c *Core) findingWorks(ctx context.Context, name string, s *watch.Spec, findings []watch.Finding) (worksOf, error) {
	out := worksOf{News: map[string]News{}}
	rows, err := c.Pool.Query(ctx, `select id, key from town.work where watch = $1`, name)
	if err != nil {
		return out, err
	}
	var open []watch.Work
	var t watch.Work
	if _, err := pgx.ForEachRow(rows, []any{&t.ID, &t.Key}, func() error {
		t.Flood = t.Key == name+"/flood"
		open = append(open, t)
		return nil
	}); err != nil {
		return out, err
	}
	findings, out.Settled, err = c.settled(ctx, name, open, findings)
	if err != nil {
		return out, err
	}
	ch := watch.Plan(open, findings, true, c.Town.Findings.Flood)
	for id, f := range ch.Feed {
		out.News[id] = News{State: NewsStill, Summary: runes.Cut(f.Summary, 300, "")}
	}
	for _, id := range append(ch.Gone, ch.EndFlood) {
		if id != "" {
			out.News[id] = News{State: NewsGone}
		}
	}
	news := ch.New
	switch {
	case ch.FloodWork != "":
		out.News[ch.FloodWork] = News{State: NewsStill, Summary: fmt.Sprintf("%d findings at once", len(ch.Flood))}
	case ch.Flood != nil: // needs no worker when none of its findings does
		quiet := !slices.ContainsFunc(findings, func(f watch.Finding) bool {
			return slices.Contains(ch.Flood, f.Key) && (f.Respond == nil || *f.Respond)
		})
		news = append(news, watch.Finding{Key: name + "/flood", Summary: fmt.Sprintf("%s: %d findings at once", name, len(ch.Flood)),
			Details: []byte(fmt.Sprintf(`{"keys": %q}`, ch.Flood[:min(len(ch.Flood), 50)])), Respond: map[bool]*bool{true: new(bool)}[quiet]})
	}
	for _, f := range news {
		nodes := f.Nodes
		if nodes == nil {
			nodes = s.Nodes
		}
		id, started, err := c.StartWork(ctx, WorkIn{Key: f.Key, Title: f.Summary, Source: SourceWatch, Watch: name, Goal: f.Summary, Nodes: nodes,
			Finding: fmt.Sprintf("key: %s\nsummary: %s\ndetails: %s", f.Key, f.Summary, runes.Cut(string(f.Details), 2500, "…")),
			Notify:  cmp.Or(f.Notify, ""), Quiet: f.Respond != nil && !*f.Respond, Hash: f.Hash(), Citizen: s.Citizen})
		if err != nil {
			return out, err
		}
		if started {
			out.Started = append(out.Started, id)
		}
	}
	return out, nil
}

// approvalBody is what the overseer reads before approving a watch: the load and the trial.
func approvalBody(name string, s *watch.Spec, res ApplyOut, output string) string {
	return fmt.Sprintf("Approve the watch %s? It runs every %s (%.0f runs an hour), timeout %s, output %s. Trial: %d findings.\n%s",
		name, town.Every(s.Every), s.CallsPerHour(), s.Timeout, s.Output, res.Findings, runes.Cut(output, 2000, ""))
}

// settled takes out of a run's findings those that are settled (docs/design/following-through.md):
// printed again, with no live Work, with the details their last Work answered. Their rows count the
// run; the rows of the watch's other keys (not printed, or printed with other details) are
// deleted, so those start a Work again when they are printed.
func (c *Core) settled(ctx context.Context, name string, open []watch.Work, findings []watch.Finding) ([]watch.Finding, int, error) {
	rows, err := c.Pool.Query(ctx, `select key, hash from town.settled where watch = $1`, name)
	if err != nil {
		return nil, 0, err
	}
	hashes, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) ([2]string, error) {
		var kh [2]string
		return kh, r.Scan(&kh[0], &kh[1])
	})
	if err != nil {
		return nil, 0, err
	}
	keep := []string{}
	var rest []watch.Finding
	for _, f := range findings {
		live := slices.ContainsFunc(open, func(w watch.Work) bool { return w.Key == f.Key })
		if !live && slices.Contains(hashes, [2]string{f.Key, f.Hash()}) && !slices.Contains(keep, f.Key) {
			keep = append(keep, f.Key)
			continue
		}
		rest = append(rest, f)
	}
	if len(hashes) == 0 {
		return rest, 0, nil
	}
	_, err = c.Pool.Exec(ctx, `with gone as (delete from town.settled where watch = $1 and not key = any($2))
		update town.settled set seen = seen + 1, seen_at = now() where watch = $1 and key = any($2)`, name, keep)
	return rest, len(keep), err
}
