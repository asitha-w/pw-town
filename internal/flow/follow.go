package flow

// Following through (docs/design/following-through.md): after its answer a Work follows what it
// proposed or changed to its end with code and brokered reads, no model. A pull request it opened
// is read on a timer until it merges or closes; then the Work waits for its proof (its finding
// gone, or the read its worker named showing what it should) and ends verified only on that.

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/dbos-inc/dbos-transact-golang/dbos"
	"github.com/jackc/pgx/v5"

	"github.com/asitha-w/pw-town/internal/plan"
	"github.com/asitha-w/pw-town/internal/runes"
)

// Forever is how long a wait that must not end for silence stays open: a Work that told the
// overseer once keeps waiting on its event, and only pw end ends it.
const Forever = 100 * 365 * 24 * time.Hour

// following is what a Work has to follow after its answer, read from its steps' results and its
// call records in one saved step.
type following struct {
	PR      *plan.PullRequest
	Step    plan.Step // the step that opened it (its connections and role run after_merge)
	GH      string    // the connection whose change printed the pull request: it is read through it
	Verify  *plan.Verify
	Changed bool // a change of the Work was carried: a call record with change yes that ran and exited 0
}

// followOf reads what the Work follows: the first pull request its steps' results name, in plan
// order, the last verify read whose connection the naming step holds, and whether it changed
// anything.
func (w *works) followOf() (following, error) {
	w.units++
	return dbos.RunAsStep(w.ctx, func(ctx context.Context) (following, error) {
		var f following
		for _, s := range w.doc.Steps {
			var r plan.Result
			b, _ := json.Marshal(w.results[s.ID])
			if w.status[s.ID] != plan.Finished || json.Unmarshal(b, &r) != nil {
				continue
			}
			if r.PullRequest != nil && f.PR == nil {
				f.PR, f.Step = r.PullRequest, s
			}
			if r.Verify != nil && slices.Contains(s.Uses, r.Verify.Connection) {
				f.Verify = r.Verify
			}
		}
		err := w.c.Pool.QueryRow(ctx, `select exists (`+changed+`)`, w.work).Scan(&f.Changed)
		if err == nil && f.PR != nil {
			f.GH, err = w.c.prConnection(ctx, w.work, *f.PR)
		}
		return f, err
	}, dbos.WithStepName(fmt.Sprintf("follow:%d", w.units)))
}

// prConnection is the connection whose change of the Work printed the pull request's URL: the
// record, not the agent, says the Work opened it, and it is read through that connection.
func (c *Core) prConnection(ctx context.Context, work string, pr plan.PullRequest) (string, error) {
	var gh string
	err := c.Pool.QueryRow(ctx, `select coalesce((select labels->>'connection' from town.record where kind = 'call' and work = $1
		and labels->>'change' = 'yes' and body->>'stdout' like '%' || $2 || '%' order by id limit 1), '')`, work, pr.URL()).Scan(&gh)
	return gh, err
}

// changed is the SQL for a change of the Work $1 that the broker carried and that exited 0.
const changed = `select 1 from town.record c where c.kind = 'call' and c.work = $1 and c.labels->>'change' = 'yes'
	and c.labels->>'refused' = 'no' and coalesce(c.labels->>'exit', c.body->>'exit_code') = '0'`

// follow is the new answer path: what the Work proposed or changed, to its end. It returns how
// the follow-through closed, whether the Work ended verified, and true when the overseer sent it
// back (another round).
func (w *works) follow(text, action string) (closed string, verified, again bool, err error) {
	f, err := w.followOf()
	if err != nil {
		return "", false, false, err
	}
	switch {
	case f.PR != nil:
		var state string
		if state, again, err = w.followPR(f, text); err != nil || again {
			return "", false, again, err
		}
		if state == "CLOSED" {
			return "unmerged", false, false, w.miss("unmerged")
		}
		if w.news.State == NewsGone { // it went before the change landed: not the change's proof
			return "gone", false, false, nil
		}
		if f.PR.AfterMerge != "" {
			if f, err = w.afterMerge(f); err != nil || w.halt != "" {
				return "", false, false, err
			}
		}
	case action != "" && action != "none":
		return w.askDone(text)
	case !f.Changed:
		return "", false, false, nil
	}
	return w.verify(f)
}

// askDone is an answer that asks the overseer to act (approval, direction, or a merge it names no
// pull request for): it waits for their done, or for them to send it back. Silence is not done:
// after DoneTimeout the Work ends unanswered.
func (w *works) askDone(text string) (string, bool, bool, error) {
	r, timedOut, err := w.ask("done", text+"\n\nReply done when it is done, or again with what is wrong (pw again).", []string{"done", "again"}, DoneTimeout)
	switch {
	case err != nil:
		return "", false, false, err
	case r.From == FromOverseer && r.Text == "again":
		return "", false, true, w.sentBack(text)
	case timedOut:
		return "no-reply", false, false, nil
	case r.From == FromNews:
		return "gone", false, false, nil
	}
	return "done", false, false, nil
}

// followPR waits on a pull request: the merge item is open on the overseer's inbox meanwhile, and
// the Work reads the pull request through the broker every follow.every; the item closes by itself
// when it merges or closes. Still open after follow.tell_after, the item is put once more, saying
// how long it has waited, and stays until it merges or closes. It returns MERGED or CLOSED.
func (w *works) followPR(f following, text string) (string, bool, error) {
	pr := f.PR
	w.mark(PhaseFollowing, map[string]any{"follow": map[string]any{"what": "pull-request", "pull_request": fmt.Sprintf("%s#%d", pr.Repo, pr.Number),
		"repo": pr.Repo, "number": pr.Number, "url": pr.URL(), "state": "OPEN", "since": w.now("pr-since")}},
		note{key: fmt.Sprintf("follow:%s#%d", pr.Repo, pr.Number), text: fmt.Sprintf("following pull request %s#%d until it merges", pr.Repo, pr.Number)})
	state := "OPEN"
	check := func() (bool, error) {
		out, err := w.read(f.GH, []string{"gh", "pr", "view", fmt.Sprint(pr.Number), "--repo", pr.Repo, "--json", "state"}, "is the pull request merged")
		var v struct{ State string }
		if err == nil && json.Unmarshal([]byte(out.Stdout), &v) == nil && v.State != "" {
			state = v.State
		}
		w.setFollow(map[string]any{"state": state, "checked_at": w.now("pr-checked")})
		return state == "MERGED" || state == "CLOSED", err
	}
	q := fmt.Sprintf("%s\n\nPull request %d on %s waits for your review: %s\nThis item closes by itself when it merges or closes. "+
		"Reply again with what is wrong (pw again).", text, pr.Number, pr.Repo, pr.URL())
	for told := 0; ; told++ {
		timeout := w.c.Town.Follow.TellAfter.D()
		if told > 0 {
			q, timeout = fmt.Sprintf("Pull request %d on %s has waited for your review for more than %s: %s\nThis item closes by itself "+
				"when it merges or closes. Reply again with what is wrong (pw again).", pr.Number, pr.Repo, w.c.Town.Follow.TellAfter.D(), pr.URL()), Forever
		}
		if done, err := check(); err != nil || done {
			return state, false, err
		}
		r, _, err := w.wait("merge", Ask{Question: q, Options: []string{"again"}, Timeout: timeout, Check: check, Every: w.c.Town.Follow.Every.D(),
			News: func() (bool, error) { _, err := w.readNews(); return false, err }})
		switch {
		case err != nil:
			return "", false, err
		case r.From == FromOverseer:
			return "", true, w.sentBack(text)
		case state == "MERGED" || state == "CLOSED":
			return state, false, nil
		}
	}
}

// afterMerge runs what the step that opened the pull request said to do once it merged, as one
// more worker step with that step's connections and role; the broker holds the Work's level and the
// worker asks leave above it. What it names to verify replaces the earlier verify read.
func (w *works) afterMerge(f following) (following, error) {
	w.setState(PhaseRunning, map[string]any{"follow": map[string]any{"what": "after-merge", "pull_request": fmt.Sprintf("%s#%d", f.PR.Repo, f.PR.Number)}})
	step := plan.Step{ID: fmt.Sprintf("merged-%d", len(w.doc.Steps)), Do: plan.DoAgent, Uses: f.Step.Uses, Role: f.Step.Role, Queue: f.Step.Queue,
		Prompt: f.PR.AfterMerge + "\n\nThe pull request " + f.PR.URL() + " merged: do this now."}
	added, err := w.check(step.ID+"-check", func() (*plan.Doc, error) {
		d := *w.doc
		d.Steps = slices.Clone(w.doc.Steps)
		return &d, d.Add([]plan.Step{step}, w.c.Town)
	})
	if err != nil || added.Err != "" {
		return f, err // refused (the plan is full): the Work goes on to verify what merged
	}
	w.doc = added.Doc
	if err := w.savePlan(); err != nil {
		return f, err
	}
	if _, err := w.runSteps(); err != nil || w.halt != "" {
		return f, err
	}
	g, err := w.followOf()
	if g.Verify != nil {
		f.Verify = g.Verify
	}
	return f, err
}

// verify waits for the proof of a change that landed: a watch's Work for its finding to go, any
// other for its verify read to show what it should. No proof after follow.tell_after is a miss
// (stuck), told to the overseer once in an item that closes by itself when the proof comes; the
// Work keeps waiting. A Work with nothing to wait on ends unverified.
func (w *works) verify(f following) (string, bool, bool, error) {
	every, tell := w.c.Town.Follow.Every.D(), w.c.Town.Follow.TellAfter.D()
	what := map[bool]string{true: "finding", false: "verify"}[w.in.Source == SourceWatch]
	if what == "verify" && f.Verify == nil {
		return "unverified", false, false, nil
	}
	fl := map[string]any{"what": what, "landed": map[bool]string{true: "merged", false: "changed"}[f.PR != nil], "since": w.now("verify-since"), "command": f.verifyLine()}
	if f.PR != nil {
		fl["pull_request"], fl["url"] = fmt.Sprintf("%s#%d", f.PR.Repo, f.PR.Number), f.PR.URL()
	}
	w.setState(PhaseFollowing, map[string]any{"follow": fl})
	var shown bool
	proof := func() (bool, error) {
		if what == "finding" {
			return w.readNews()
		}
		out, err := w.read(f.Verify.Connection, f.Verify.Command, "does the change show")
		shown = err == nil && out.ExitCode != nil && *out.ExitCode == 0 && strings.Contains(out.Stdout, f.Verify.Shows)
		w.setFollow(map[string]any{"checked_at": w.now("verify-checked")})
		return shown, err
	}
	closed := map[bool]string{true: "gone", false: "shown"}[what == "finding"]
	if w.news.State == NewsGone && what == "finding" {
		return closed, true, false, nil
	}
	start, err := dbos.RunAsStep(w.ctx, func(context.Context) (time.Time, error) { return time.Now(), nil }, dbos.WithStepName(fmt.Sprintf("verify-start:%d", w.units)))
	for n := 0; err == nil; n++ { // quiet until follow.tell_after: the proof now, then news or a read every follow.every
		ok, perr := proof()
		if err = perr; err != nil || ok {
			return closed, ok, false, err
		}
		var left time.Duration
		if left, err = dbos.RunAsStep(w.ctx, func(context.Context) (time.Duration, error) { return tell - time.Since(start), nil },
			dbos.WithStepName(fmt.Sprintf("verify-left:%d:%d", w.units, n))); err != nil || left <= 0 {
			break
		}
		if what == "finding" {
			if ok, err = w.awaitNews(left); ok {
				return closed, true, false, err
			}
		} else {
			_, err = dbos.Sleep(w.ctx, min(every, left))
		}
	}
	if err != nil {
		return "", false, false, err
	}
	if err := w.miss("stuck"); err != nil {
		return "", false, false, err
	}
	q := fmt.Sprintf("This Work's change landed more than %s ago, and %s. It keeps waiting, and this item closes by itself when %s. "+
		"Reply again with what is wrong (pw again), or end it (pw end).", tell,
		map[bool]string{true: "its finding is still there", false: "its check does not show it: " + runes.Cut(f.verifyLine(), 300, "…")}[what == "finding"],
		map[bool]string{true: "the finding goes", false: "the check shows it"}[what == "finding"])
	a := Ask{Question: q, Options: []string{"again"}, Timeout: Forever, News: w.readNews}
	if what == "verify" {
		a.News, a.Check, a.Every = nil, proof, every
	}
	r, timedOut, err := w.wait("stuck", a)
	switch {
	case err != nil:
		return "", false, false, err
	case r.From == FromOverseer:
		return "", false, true, w.sentBack("")
	case timedOut:
		return "unverified", false, false, nil
	}
	return closed, true, false, nil
}

// verifyLine is the verify read as a person reads it.
func (f following) verifyLine() string {
	if f.Verify == nil {
		return ""
	}
	return strings.Join(f.Verify.Command, " ") + " shows " + fmt.Sprintf("%q", f.Verify.Shows)
}

// sentBack is the overseer's again on an answer: the words came as news before the reply; the
// Work works another round without its done rule.
func (w *works) sentBack(text string) error {
	if _, err := w.readNews(); err != nil {
		return err
	}
	w.doc.Done = ""
	w.note = "the overseer sent your answer back (" + runes.Cut(text, 300, "…") + "): what they said is above; work another round"
	w.setState(PhaseRunning, map[string]any{"answer": nil, "by": nil, "follow": nil})
	return nil
}

// read runs one brokered read for the Work itself (caller work): the broker carries only reads for
// it, through the one connection named, and records it like any call.
func (w *works) read(connection string, argv []string, why string) (CallOut, error) {
	w.units++
	id, err := dbos.RunAsStep(w.ctx, func(context.Context) (string, error) { return NewCallID(), nil }, dbos.WithStepName(fmt.Sprintf("call:%d", w.units)))
	if err != nil {
		return CallOut{}, err
	}
	h, err := dbos.RunWorkflow(w.ctx, w.c.call, CallIn{ID: id, By: "work", Run: w.work, Work: w.work, Uses: []string{connection}, Connection: connection,
		Argv: argv, Reason: why, TimeoutS: 60}, dbos.WithWorkflowID(id), dbos.WithQueue(w.c.F.Queues[QueueCore]),
		dbos.WithWorkflowAttributes(attrs(WfCall, w.work, map[string]any{"run": w.work})))
	if err != nil {
		return CallOut{}, err
	}
	return h.GetResult()
}

// awaitNews waits up to d for news of the Work's finding; true when it is gone.
func (w *works) awaitNews(d time.Duration) (bool, error) {
	n, ok, err := recvNews(w.ctx, d)
	if err != nil || !ok {
		return false, err
	}
	gone, err := w.takeNews([]News{n})
	if err != nil || gone {
		return gone, err
	}
	return w.readNews()
}

// miss writes a miss against the playbook version the Work runs on, once per kind: unmerged,
// stuck. Standing counts it (docs/design/levels.md).
func (w *works) miss(kind string) error {
	_, err := dbos.RunAsStep(w.ctx, func(ctx context.Context) (bool, error) {
		_, err := w.c.Pool.Exec(ctx, `insert into town.record (kind, name, work, labels) select $1, $2, id, jsonb_strip_nulls(jsonb_build_object(
			'playbook', state->'playbook'->>'id', 'version', state->'playbook'->>'version')) from town.work where id = $3
			and not exists (select 1 from town.record where kind = $1 and name = $2 and work = $3)`, RecordMiss, kind, w.work)
		return true, err
	}, dbos.WithStepName("miss:"+kind))
	return err
}

// setFollow merges into what the Work follows (state.follow), as a step.
func (w *works) setFollow(more map[string]any) {
	b, _ := json.Marshal(more)
	w.units++
	dbos.RunAsStep(w.ctx, func(ctx context.Context) (bool, error) {
		_, err := w.c.Pool.Exec(ctx, `update town.work set state = jsonb_set(state, '{follow}', coalesce(state->'follow', '{}') || $2) where id = $1`, w.work, b)
		return true, err
	}, dbos.WithStepName(fmt.Sprintf("state:%d", w.units)))
}

// now is the time, as a saved step.
func (w *works) now(name string) time.Time {
	w.units++
	t, _ := dbos.RunAsStep(w.ctx, func(context.Context) (time.Time, error) { return time.Now().UTC(), nil },
		dbos.WithStepName(fmt.Sprintf("%s:%d", name, w.units)))
	return t
}

// cameBack is what a watch's finding brings from its key's last Work, in the transaction that
// starts the next: that Work's knowledge node is read first, and when it ended verified less than
// follow.came_back ago on the same details (the finding's hash on its record) the new Work came
// back (its readable id is returned) and a miss counts against that Work's playbook version. The
// same key with other details is a new breakage, not the fix failing: no miss.
func (c *Core) cameBack(ctx context.Context, tx pgx.Tx, id string, in *WorkIn) (string, error) {
	if in.Source != SourceWatch || in.Again != nil {
		return "", nil
	}
	var prev, short, outcome string
	var recent bool
	err := tx.QueryRow(ctx, `select work, coalesce(town.id_of('work', work), ''), labels->>'outcome', at > now() - make_interval(secs => $3)
		and coalesce(labels->>'hash' = $4, false) from town.record where kind = $1 and name = $2 order by at desc limit 1`,
		RecordWork, in.Key, c.Town.Follow.CameBack.D().Seconds(), in.Hash).Scan(&prev, &short, &outcome, &recent)
	if err == pgx.ErrNoRows {
		return "", nil
	} else if err != nil {
		return "", err
	}
	if node, _ := WorkNode(ctx, tx, prev, short); node != "" && !slices.Contains(in.Nodes, node) {
		in.Nodes = append([]string{node}, in.Nodes...)
	}
	if outcome != "verified" || !recent {
		return "", nil
	}
	_, err = tx.Exec(ctx, `insert into town.record (kind, name, work, run, labels) select $1, 'came-back', work, $3,
		jsonb_strip_nulls(jsonb_build_object('playbook', labels->>'playbook', 'version', labels->>'version')) from town.record
		where kind = $2 and work = $4`, RecordMiss, RecordWork, id, prev)
	return cmp.Or(short, prev), err // its readable id, or its id once that is pruned
}
