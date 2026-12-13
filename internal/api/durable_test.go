package api

import (
	"context"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/dbos-inc/dbos-transact-golang/dbos"

	"github.com/asitha-w/pw-town/internal/api/client"
	"github.com/asitha-w/pw-town/internal/flow"
)

// TestDurable: the core falls over and comes back. A Work mid-run gets its run's result and runs
// nothing twice; a Work that waits still waits, under the same item, in a cache rebuilt from DBOS;
// a Work whose core died inside a unit (after its Mayor planned) replays it, the Mayor is not asked
// again, and every unit leaves one record. A cache made to
// differ from DBOS is the problem waits-differ. A run that never reports fails at its deadline and is
// tried once more.
func TestDurable(t *testing.T) {
	l := startLiveTown(t)
	ctx := context.Background()
	release := make(chan struct{})
	var deadlineRuns sync.Map
	scenes := map[string]*scene{
		"midrun": {work: func(ctx dbos.Context, in flow.StepIn, tok, rc *client.Client) flow.StepOut {
			<-release
			return finding("survived", 0.9)
		}},
		"waiting": {judge: func(p string, n int) map[string]any {
			if !strings.Contains(p, "The overseer replied") {
				return map[string]any{"verdict": "ask", "question": "Is the shop open on Sundays?", "why": "only you know"}
			}
			return nil
		}},
		"replay": {},
		"deadline": {work: func(ctx dbos.Context, in flow.StepIn, tok, rc *client.Client) flow.StepOut {
			deadlineRuns.Store(in.Run, true)
			if strings.HasSuffix(in.Run, ".A.1") {
				time.Sleep(6 * time.Second) // a runner that never answers in time
			}
			return finding("in time", 0.9)
		}},
	}
	fakeAgents(t, l, scenes)

	reached := make(chan struct{})
	var once sync.Once
	wait, _ := ask(t, l, "[s:waiting] opening hours")
	before := awaitWait(t, l, wait, "open on Sundays")
	mid, _ := ask(t, l, "[s:midrun] slow checkout") // holds the one agents slot of the fake runner until released
	eventually(t, 30*time.Second, "midrun's step runs", func() bool { _, _, runs := scenes["midrun"].seen(); return len(runs) == 1 })
	l.srv.Core.Hook = func(p string) {
		if p == "unit:"+flow.UnitJudge {
			once.Do(func() { close(reached) })
			select {} // the core dies here, after the Mayor's plan ended and before the turn's record
		}
	}
	replay, _ := ask(t, l, "[s:replay] a replayed round")
	select {
	case <-reached:
	case <-time.After(60 * time.Second):
		t.Fatal("never reached the end of the plan's turn")
	}
	l.restart(t)

	if got := l.srv.Core.Waits.Of(wait); len(got) != 1 || got[0].Item != before.Item || got[0].Question != before.Question {
		t.Fatalf("the rebuilt cache: %+v, was %+v", got, before)
	}
	if err := reply(l, before.Item, "no"); err != nil {
		t.Fatal(err)
	}
	close(release)
	for _, id := range []string{mid, wait, replay} {
		if o := awaitWork(t, l, id); o.Outcome != "answered" {
			t.Fatalf("%s after the restart: %+v", id, o)
		}
	}
	for name, want := range map[string]int{"midrun": 1, "waiting": 1, "replay": 1} { // before the cache check's Work below
		plans, judges, runs := scenes[name].seen()
		if len(plans) != 1 || len(judges) != map[string]int{"waiting": 2}[name]+map[bool]int{true: 1}[name != "waiting"] || len(runs) != want {
			t.Fatalf("%s ran again after the restart: %d plans, %d judges, %d workers", name, len(plans), len(judges), len(runs))
		}
	}
	var twice, units int
	pool := l.srv.Pool // the new core's
	pool.QueryRow(ctx, `select count(*) from (select 1 from town.record where kind = 'unit' and work = $1
		group by name, run, measures->>'steps_from' having count(*) > 1) d`, replay).Scan(&twice)
	pool.QueryRow(ctx, `select count(*) from town.record where kind = 'unit' and work = $1 and name = $2`, replay, flow.UnitJudge).Scan(&units)
	if twice != 0 || units != 2 {
		t.Fatalf("the replayed Work: %d units recorded twice, %d judge records (want the plan and the answer)", twice, units)
	}

	// the cache made to differ from DBOS is a problem the Doctor shows, until a check finds them agree
	again, _ := ask(t, l, "[s:waiting] closing hours")
	w := awaitWait(t, l, again, "open on Sundays")
	problems := func() []string {
		var ps []struct{ ID string }
		l.session.Do(ctx, "GET", "/v1/problems", nil, &ps)
		var ids []string
		for _, p := range ps {
			ids = append(ids, p.ID)
		}
		return ids
	}
	l.srv.Core.Waits.Forget()
	if diff, err := l.srv.Core.CheckWaits(ctx); err != nil || len(diff) != 1 || !slices.Contains(problems(), "waits-differ") {
		t.Fatalf("a cache that lost a wait: %v %v, problems %v", diff, err, problems())
	}
	if diff, _ := l.srv.Core.CheckWaits(ctx); len(diff) != 0 || slices.Contains(problems(), "waits-differ") {
		t.Fatalf("after the check made them agree: %v, problems %v", diff, problems())
	}
	if err := reply(l, w.Item, "yes"); err != nil {
		t.Fatal(err)
	}
	awaitWork(t, l, again)

	// a core that stops after a wait's item is issued and before DBOS holds the wait: the next core
	// replays it into the inbox at once, not at the cache's next check a minute on
	gap := make(chan struct{})
	var opened sync.Once
	l.srv.Core.Hook = func(p string) {
		if p == "wait-opened" {
			opened.Do(func() { close(gap) })
			select {}
		}
	}
	cut, _ := ask(t, l, "[s:waiting] holiday hours")
	select {
	case <-gap:
	case <-time.After(60 * time.Second):
		t.Fatal("the wait never opened")
	}
	l.restart(t)
	eventually(t, 20*time.Second, "the cut wait is in the inbox", func() bool { return len(l.srv.Core.Waits.Of(cut)) == 1 })
	if err := reply(l, l.srv.Core.Waits.Of(cut)[0].Item, "yes"); err != nil {
		t.Fatal(err)
	}
	awaitWork(t, l, cut)

	// a run that never reports fails at its deadline and is tried once more
	was := flow.StepDeadline
	flow.StepDeadline = 2 * time.Second
	t.Cleanup(func() { flow.StepDeadline = was })
	late, _ := ask(t, l, "[s:deadline] a run that never reports")
	if o := awaitWork(t, l, late); o.Outcome != "answered" {
		t.Fatalf("after the deadline: %+v", o)
	}
	if _, ok := deadlineRuns.Load(late + ".A.2"); !ok || records(t, l, `kind = 'unit' and name = 'agent' and work = $1 and labels->>'reason' = 'deadline'`, late) != 1 {
		t.Fatalf("A.1 did not fail at its deadline, or A was not tried again")
	}
}
