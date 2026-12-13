package flow

// A citizen (docs/design/citizens.md): a Work run by one agent at a time. A fresh agent wakes with
// the goal, the playbook, the knowledge, the ledger code wrote and what just happened; it works
// through the broker at the Work's level until it asks, waits or finishes; the Work waits durably
// on what it asked for and wakes the next fresh agent, which goes on from the ledger. Its answer is
// looked at by the Mayor before it is told or counted, then followed as a planned Work's is. No
// plan is written, no Mayor plans, and there are no rounds of workers.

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
	"github.com/asitha-w/pw-town/internal/town"
	"github.com/asitha-w/pw-town/internal/watch"
)

// NoProgress is how many wakes in a row may make no progress before the overseer is asked.
var NoProgress = 2

// LedgerCap is the most characters of ledger a prompt carries: the newest lines are kept.
const LedgerCap = 16000

// citizens is one run of the citizen workflow: a Work, and what tells its progress.
type citizens struct {
	*works
	step   plan.Step       // what every wake holds: connections, role, queue
	seen   map[string]bool // commands earlier wakes ran: connection and argv
	denied map[string]bool // leave the overseer refused, by connection and argv
	last   string          // what the last wake ended on
	idle   int             // wakes in a row that made no progress
	told   int             // the overseer's words already on the ledger
	limit  int             // judge rounds allowed before the overseer is asked
}

// woke is what one wake did, as its progress is told: each command it ran (connection and argv),
// how many no earlier wake ran, and what it ended on.
type woke struct {
	Commands []string
	Fresh    int
	Subject  string
}

func (c *Core) citizen(ctx dbos.Context, in WorkIn) (WorkOut, error) {
	w, st, err := c.begin(ctx, in, WfCitizen)
	if err != nil {
		return WorkOut{}, err
	}
	w.levels, w.follows = true, true
	s, err := dbos.RunAsStep(ctx, func(sctx context.Context) (plan.Step, error) { return c.holds(sctx, in, st.Plan) }, dbos.WithStepName("holds"))
	if err != nil {
		return WorkOut{}, err
	}
	z := &citizens{works: w, step: s, seen: map[string]bool{}, denied: map[string]bool{}, told: len(w.said), limit: w.set.MaxRounds}
	w.doc = &plan.Doc{Goal: in.Goal}
	return z.live()
}

// holds is what every wake of a citizen holds: a watch's connections and role, else those of the
// steps the start found (a known playbook's, a job's), else every connection of the town.
func (c *Core) holds(ctx context.Context, in WorkIn, d *plan.Doc) (plan.Step, error) {
	s := plan.Step{ID: "citizen", Do: plan.DoAgent, Queue: QueueAgents}
	if d != nil {
		for _, st := range d.Steps {
			for _, u := range st.Uses {
				if !slices.Contains(s.Uses, u) {
					s.Uses = append(s.Uses, u)
				}
			}
			s.Role, s.Queue = cmp.Or(s.Role, st.Role), cmp.Or(st.Queue, s.Queue)
		}
	}
	var body string
	if in.Watch != "" && c.Pool.QueryRow(ctx, `select body from town.defs where kind = 'watch' and name = $1 and state = 'active'`, in.Watch).Scan(&body) == nil {
		if spec, err := watch.Parse(body); err == nil {
			s.Uses, s.Role = c.watchConnections(*spec), cmp.Or(spec.Role, s.Role)
		}
	}
	if len(s.Uses) == 0 {
		for n := range c.Town.Connections {
			s.Uses = append(s.Uses, n)
		}
		slices.Sort(s.Uses)
	}
	return s, nil
}

// live wakes the citizen until the Work ends: before each wake its spend, after it its progress,
// then what the wake ended on.
func (z *citizens) live() (WorkOut, error) {
	if end, out, err := z.quiet(); end {
		return out, err
	}
	happened := "You are the first agent on this Work."
	if z.in.Again != nil {
		happened = fmt.Sprintf("The overseer sent %s, an earlier Work of this key, back (its node is in your knowledge): %s", z.in.Again.Of, z.in.Again.Words)
	}
	for {
		if gone, err := z.goneNow(); err != nil || gone {
			return z.end("unanswered", "gone", "", err)
		}
		if why := z.outOfRounds(0, 1); why != "" {
			if ok, out, err := z.askMore(why, "This Work reached limits.work_usd."); !ok {
				return out, err
			}
		}
		if ok, err := z.awaitRunners([]plan.Step{z.step}); err != nil || !ok {
			return z.end("stopped", "no-runner", "", err)
		}
		out, wk, err := z.wake(happened)
		if err != nil || z.halt != "" {
			return z.end("stopped", z.halt, "", err)
		}
		if out.Reason != HaltKill { // a run the kill switch stopped says nothing about progress
			if out.Outcome == "failed" || wk.Fresh == 0 && wk.Subject == z.last {
				z.idle++
			} else {
				z.idle = 0
			}
			z.last = wk.Subject
		}
		if z.idle >= NoProgress {
			if ok, out, err := z.askMore("no-progress", fmt.Sprintf("This Work's citizen woke %d times in a row without progress: "+
				"no command it had not run before, and it ended on the same thing (%s).", z.idle, runes.Cut(wk.Subject, 200, "…"))); !ok {
				return out, err
			}
			z.idle = 0
		}
		switch {
		case out.Outcome == "result":
			var done bool
			var wo WorkOut
			if happened, done, wo, err = z.look(out.Result); done {
				return wo, err
			}
		case out.Leave != "" && z.denied[wk.Subject]:
			happened = "The overseer already said no to exactly this command for this Work: do not ask again. Finish, saying what you would have changed and why."
		case out.Leave != "":
			from, told, lerr := z.leave(out.Leave, out.Question)
			if lerr == nil && from == "town" && strings.HasPrefix(told, "No leave (the overseer said no") {
				z.denied[wk.Subject] = true
			}
			happened, err = told, lerr
		case out.Wait != nil:
			happened, err = z.waitFor(*out.Wait)
		case out.Outcome == "parked":
			var end bool
			var wo WorkOut
			if happened, end, wo, err = z.question(out.Question, out.Options, ""); end {
				return wo, err
			}
		case out.Reason == HaltKill:
			happened = "The town was stopped (pw stop) while the last agent worked, and it runs again now. The ledger has every command it ran."
		default:
			happened = "The last agent's run ended without a result or a question (" + out.Reason + "). The ledger has every command it ran: go on from there."
		}
		if err != nil {
			return WorkOut{}, err
		}
	}
}

// askMore asks the overseer whether the citizen may go on past a limit: more, or stop (silence is
// stop). Stopped, the Work ends unanswered with the limit as its reason.
func (z *citizens) askMore(why, said string) (bool, WorkOut, error) {
	r, timedOut, err := z.ask("limit", said+" Reply more to let its citizen go on, or stop.", []string{"more", "stop"}, z.set.QuestionTimeout)
	if err != nil || timedOut || r.Text != "more" {
		out, err := z.end("unanswered", cmp.Or(map[bool]string{true: "gone"}[r.From == FromNews], why), "", err)
		return false, out, err
	}
	return true, WorkOut{}, nil
}

// wake runs one fresh agent: its prompt from the ledger as it stands, one agent run at the Work's
// level as a gated unit (the kill switch holds it, a day limit asks), and the ledger's lines for
// what it did.
func (z *citizens) wake(happened string) (StepOut, woke, error) {
	var out StepOut
	var wk woke
	err := z.unit(Unit{Name: UnitRounds, Gated: true}, func(rec *Rec) error {
		z.wakes++
		n, s := z.wakes, z.step
		wf, step := fmt.Sprintf("%s.citizen.c%d", z.work, n), fmt.Sprintf("citizen.%d", n)
		rec.Measures["wake"] = float64(n)
		profile := map[bool]string{true: "citizen", false: "worker"}[z.c.Town.Agents["citizen"] != (town.Agent{})]
		set := z.c.capped(z.c.Town.AgentSettings(profile))
		if role, ok := z.c.Town.Roles[s.Role]; ok {
			profile = role.Name
			if role.Model != "" {
				set.Model = role.Model
			}
		}
		said := slices.Clone(z.said[z.told:])
		z.told = len(z.said)
		prompt, err := dbos.RunAsStep(z.ctx, func(ctx context.Context) (string, error) {
			return z.c.wakePrompt(ctx, z.work, z.short, z.brief, s, n, happened, said)
		}, dbos.WithStepName(fmt.Sprintf("wake:%d", n)))
		if err != nil {
			return err
		}
		z.setState(PhaseRunning, map[string]any{"wakes": n})
		h, err := z.startRun(wf, StepIn{Kind: "citizen", Prompt: prompt, Profile: profile, Settings: set, Uses: s.Uses}, s.Queue, step, n, z.name(s.ID, "", s.Uses))
		if err != nil {
			return err
		}
		if out, err = z.awaitRun(wf, "citizen", profile, step, h, n); err != nil {
			return err
		}
		seen := z.seen
		wk, err = dbos.RunAsStep(z.ctx, func(ctx context.Context) (woke, error) { return z.c.wakeEnd(ctx, z.work, z.short, wf, n, out, seen) },
			dbos.WithStepName(fmt.Sprintf("woke:%d", n)))
		for _, c := range wk.Commands {
			z.seen[c] = true
		}
		return err
	})
	return out, wk, err
}

// wakePrompt writes the wake's first ledger lines (what the overseer said since the last wake, the
// wake and the level in force) and builds its prompt from the ledger as it stands.
func (c *Core) wakePrompt(ctx context.Context, id, short string, br plan.Brief, s plan.Step, n int, happened string, said []string) (string, error) {
	lv, _, err := c.workLevel(ctx, id, "", nil)
	if err != nil {
		return "", err
	}
	level := lv.Level + ": " + lv.Why
	var ns []note
	for i, t := range said {
		ns = append(ns, note{key: fmt.Sprintf("said:%d:%d", n, i), text: "the overseer said (pw say): " + t})
	}
	ns = append(ns, note{key: fmt.Sprintf("wake:%d", n), text: fmt.Sprintf("wake %d: %s Level %s", n, runes.Cut(firstLine(happened), 300, "…"), level)})
	if err := c.ledger(ctx, id, short, ns...); err != nil {
		return "", err
	}
	text, err := c.ledgerText(ctx, id, short)
	s.Prompt = plan.CitizenTask
	return plan.CitizenPrompt(br, s, text, happened, level, c.Town), err
}

// ledgerText is the Work's ledger as an agent reads it: its node's log lines, oldest first, each
// with its age; past LedgerCap the oldest are left out.
func (c *Core) ledgerText(ctx context.Context, id, short string) (string, error) {
	node, _ := WorkNode(ctx, c.Pool, id, short)
	rows, err := c.Pool.Query(ctx, `select at, text from knowledge.entries where node_id = $1 and section = 'log' order by at, id`, node)
	if err != nil {
		return "", err
	}
	var lines []string
	var at time.Time
	var text string
	if _, err := pgx.ForEachRow(rows, []any{&at, &text}, func() error {
		lines = append(lines, fmt.Sprintf("- [%s ago] %s", age(time.Since(at)), strings.ReplaceAll(text, "\n", "\n  ")))
		return nil
	}); err != nil {
		return "", err
	}
	out, cut := strings.Join(lines, "\n"), false
	for len(out) > LedgerCap && len(lines) > 1 {
		lines, cut = lines[1:], true
		out = strings.Join(lines, "\n")
	}
	if cut {
		out = "- (older lines left out: pw know logs work/" + short + ")\n" + out
	}
	return out, nil
}

// age is a duration as a ledger line's age: 40s, 14m, 3h12m, 2d.
func age(d time.Duration) string {
	switch {
	case d < time.Minute:
		return fmt.Sprintf("%ds", int(d.Seconds()))
	case d < time.Hour:
		return fmt.Sprintf("%dm", int(d.Minutes()))
	case d < 48*time.Hour:
		return fmt.Sprintf("%dh%02dm", int(d.Hours()), int(d.Minutes())%60)
	}
	return fmt.Sprintf("%dd", int(d.Hours()/24))
}

// wakeEnd writes the ledger's lines for one wake, from the record: each command its agent ran
// (what was asked, through which connection, read or change, carried or refused, the exit code,
// never the output), then what it ended on with its own notes. It returns what tells progress.
func (c *Core) wakeEnd(ctx context.Context, id, short, run string, n int, out StepOut, seen map[string]bool) (woke, error) {
	var wk woke
	rows, err := c.Pool.Query(ctx, `select id, labels->>'call', coalesce(labels->>'connection', ''), coalesce(body->>'tool', ''), coalesce(body->'argv', '[]'),
		coalesce(labels->>'change', ''), coalesce(labels->>'state', ''), coalesce(labels->>'leave', ''), coalesce(body->>'exit_code', ''),
		coalesce(body->>'rule', '') from town.record where kind = $1 and run = $2 order by id`, RecordCall, run)
	if err != nil {
		return wk, err
	}
	var ns []note
	var rec int64
	var call, conn, tool, change, state, leave, exit, rule, leaveCmd string
	var argv []string
	if _, err := pgx.ForEachRow(rows, []any{&rec, &call, &conn, &tool, &argv, &change, &state, &leave, &exit, &rule}, func() error {
		cmd := strings.Join(append([]string{tool}, argv...), " ")
		key := conn + " " + cmd
		if !seen[key] && !slices.Contains(wk.Commands, key) {
			wk.Fresh++
		}
		wk.Commands = append(wk.Commands, key)
		if call == out.Leave {
			leaveCmd = key
		}
		how := map[string]string{"yes": "change, ", "no": "read, "}[change]
		switch {
		case state == "refused":
			how += "refused: " + runes.Cut(firstLine(rule), 160, "…")
		case state == "lost":
			how += "lost: no runner finished it, so it may or may not have run; read before you act"
		case state != "done":
			how += "still running when the agent ended"
		case change == "yes" && exit == "0":
			how += "CARRIED, exit 0: it happened, never run it again"
		default:
			how += "carried, exit " + exit
		}
		if leave != "" {
			how += " (under leave " + leave + ")"
		}
		ns = append(ns, note{key: fmt.Sprintf("call:%d", rec), text: fmt.Sprintf("wake %d: %s through %s: %s (%s)", n, runes.Cut(cmd, 400, "…"), conn, how, call)})
		return nil
	}); err != nil {
		return wk, err
	}
	var end string
	switch {
	case out.Outcome == "result":
		var r plan.Result
		json.Unmarshal(out.Result, &r)
		end, wk.Subject = "finished: "+runes.Cut(r.Finding, 1500, "…"), "result "+hashOf(r.Finding)
		if p := r.PullRequest; p != nil {
			end += fmt.Sprintf(" (pull request %s#%d)", p.Repo, p.Number)
		}
		if v := r.Verify; v != nil {
			end += fmt.Sprintf("; its proof: %s shows %q", strings.Join(v.Command, " "), v.Shows)
		}
	case out.Leave != "":
		end, wk.Subject = "asked leave for "+out.Leave+": "+out.Question, "leave "+leaveCmd
	case out.Wait != nil:
		b, _ := json.Marshal(out.Wait)
		end, wk.Subject = "waits for "+waitText(*out.Wait), "wait "+string(b)
	case out.Outcome == "parked":
		end, wk.Subject = "asked the overseer: "+out.Question, "question "+out.Question
	default:
		end, wk.Subject = "ended without a result or a question ("+out.Reason+")", "failed"
	}
	if out.Notes != "" {
		end += ". Its notes (the agent's own): " + runes.Cut(out.Notes, 1500, "…")
	}
	ns = append(ns, note{key: fmt.Sprintf("woke:%d", n), text: fmt.Sprintf("wake %d %s", n, end)})
	return wk, c.ledger(ctx, id, short, ns...)
}

// waitText is a citizen's wait as the ledger says it.
func waitText(wf WaitFor) string {
	switch {
	case wf.PullRequest != nil:
		return fmt.Sprintf("pull request %s#%d to merge or close", wf.PullRequest.Repo, wf.PullRequest.Number)
	case wf.Gone:
		return "its finding to go" + map[bool]string{true: ", at most " + wf.After}[wf.After != ""]
	}
	return "a time: " + wf.After
}

// look is the independent look at a citizen's result: a Mayor turn reads the ledger and the result
// (the citizen's own report is not evidence). An answer is told and followed as a planned Work's
// (answer), and look returns done with how the Work ended. Otherwise it returns what the next wake
// is told. Judge rounds count against limits.max_rounds.
func (z *citizens) look(raw json.RawMessage) (string, bool, WorkOut, error) {
	var res map[string]any
	json.Unmarshal(raw, &res)
	s := z.step // each finished wake is a step of the Work's record: following takes the first pull request and the last proof
	s.ID = fmt.Sprintf("wake-%d", z.wakes)
	z.doc.Steps = append(z.doc.Steps, s)
	z.results[s.ID], z.status[s.ID] = res, plan.Finished
	note := ""
	for {
		if why := z.outOfRounds(z.round, z.limit); why != "" {
			if ok, out, err := z.askMore(why, map[string]string{"out-of-rounds": "This Work used its judge rounds without an answer.",
				"spend-limit": "This Work reached limits.work_usd without an answer."}[why]); !ok {
				return "", true, out, err
			}
			z.limit = z.round + z.set.MaxRounds
		}
		z.round++
		z.setState(PhaseJudging, map[string]any{"round": z.round})
		text, err := dbos.RunAsStep(z.ctx, func(ctx context.Context) (string, error) { return z.c.ledgerText(ctx, z.work, z.short) },
			dbos.WithStepName(fmt.Sprintf("ledger:%d", z.round)))
		if err != nil {
			return "", true, WorkOut{}, err
		}
		t, err := z.mayorTurn(plan.CitizenJudgePrompt(z.brief, text, string(raw), note), z.round)
		if err != nil || z.halt != "" {
			out, err := z.end("stopped", z.halt, "", err)
			return "", true, out, err
		}
		switch {
		case t == nil:
			note = "the last judge turn failed; judge again"
		case t.Verdict == "answer":
			out, again, err := z.answer(t.Answer, t.Action, "judge", t.Learn)
			if !again || err != nil {
				return "", true, out, err
			}
			return "The overseer sent the answer back: " + last(z.said), false, out, nil
		case t.Verdict == "more":
			return "The Mayor looked at your result and sent it back: " + cmp.Or(t.Replies["citizen"], t.Why), false, WorkOut{}, nil
		case t.Verdict == "ask":
			told, end, out, err := z.question(t.Question+"\n\nWhy: "+t.Why, nil, "The Mayor looked at your result and asked the overseer: "+t.Question)
			return told, end, out, err
		case t.Verdict == "later":
			after, _ := plan.LaterAfter(t.After) // checked with the turn (plan.CheckTurn)
			z.setState(PhaseLater, map[string]any{"later": after.String()})
			if _, err := dbos.Sleep(z.ctx, after); err != nil {
				return "", true, WorkOut{}, err
			}
			return "The Mayor asked to look again later (" + t.Why + "); it is later now.", false, WorkOut{}, nil
		}
	}
}

// question asks the overseer directly, with no Mayor between, and says what the next wake is
// told: their words, verbatim (also on the ledger). Past the question timeout the citizen goes on
// with its best assumption, or with hitl.on_question_timeout fail the Work ends.
func (z *citizens) question(q string, options []string, asked string) (string, bool, WorkOut, error) {
	r, timedOut, err := z.ask("question", q, options, z.set.QuestionTimeout)
	switch {
	case err != nil:
		return "", true, WorkOut{}, err
	case r.From == FromNews:
		return "The finding went while the question waited.", false, WorkOut{}, nil
	case timedOut && z.set.OnTimeout == "fail":
		out, err := z.end("unanswered", "no-reply", "", nil)
		return "", true, out, err
	case timedOut:
		return strings.TrimSpace(asked + fmt.Sprintf("\nNo reply within %s: go on with your best assumption, and say it in your result.", z.set.QuestionTimeout)), false, WorkOut{}, nil
	}
	z.mark("", nil, note{key: fmt.Sprintf("said:wait:%d", z.waits), text: "the overseer said: " + r.Text})
	return strings.TrimSpace(asked + "\nThe overseer replied: " + r.Text), false, WorkOut{}, nil
}

// waitFor waits for what a citizen asked (pw wait), with what following through built: a pull
// request read through the broker until it merges or closes (its merge item open meanwhile), the
// finding's news until it goes, or a durable sleep. It returns what the next wake is told.
func (z *citizens) waitFor(wf WaitFor) (string, error) {
	switch {
	case wf.PullRequest != nil:
		pr := *wf.PullRequest
		gh, err := dbos.RunAsStep(z.ctx, func(ctx context.Context) (string, error) { return z.c.prConnection(ctx, z.work, pr) },
			dbos.WithStepName(fmt.Sprintf("pr:%d", z.wakes)))
		if err != nil {
			return "", err
		}
		state, again, err := z.followPR(following{PR: &pr, GH: gh}, "This Work's citizen waits for this pull request before it goes on.")
		z.setState(PhaseRunning, map[string]any{"follow": nil})
		switch {
		case err != nil:
			return "", err
		case again:
			return "The overseer sent the pull request back: " + last(z.said), nil
		case state == "CLOSED":
			return fmt.Sprintf("Pull request %s#%d closed unmerged: the overseer said no to that change.", pr.Repo, pr.Number), z.miss("unmerged")
		}
		return fmt.Sprintf("Pull request %s#%d merged.", pr.Repo, pr.Number), nil
	case wf.Gone:
		d := z.c.Town.Follow.TellAfter.D()
		if wf.After != "" {
			d, _ = town.ParseDuration(wf.After)
		}
		z.mark(PhaseFollowing, map[string]any{"follow": map[string]any{"what": "finding"}}, note{key: fmt.Sprintf("gone:%d", z.wakes), text: "waiting for the finding to go, at most " + d.String()})
		gone, start := z.news.State == NewsGone, z.now("gone-since")
		for i := 0; !gone; i++ {
			left, err := dbos.RunAsStep(z.ctx, func(context.Context) (time.Duration, error) { return d - time.Since(start), nil },
				dbos.WithStepName(fmt.Sprintf("gone-left:%d:%d", z.wakes, i)))
			if err != nil {
				return "", err
			}
			if left <= 0 {
				break
			}
			if gone, err = z.awaitNews(left); err != nil {
				return "", err
			}
		}
		told := map[bool]string{true: "The finding went: the watch no longer prints it.", false: "The finding is still there after " + d.String() + "."}[gone]
		z.mark(PhaseRunning, map[string]any{"follow": nil}, note{key: fmt.Sprintf("gone-closed:%d", z.wakes), text: told})
		return told, nil
	}
	d, _ := plan.LaterAfter(wf.After) // checked when it was asked
	z.mark(PhaseLater, map[string]any{"later": d.String()}, note{key: fmt.Sprintf("later:%d", z.wakes), text: "waiting " + d.String()})
	if _, err := dbos.Sleep(z.ctx, d); err != nil {
		return "", err
	}
	return fmt.Sprintf("It is later now: you asked to wait %s.", d), nil
}

func last(xs []string) string {
	if len(xs) == 0 {
		return "(no words)"
	}
	return xs[len(xs)-1]
}
