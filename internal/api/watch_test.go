package api

import (
	"context"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/dbos-inc/dbos-transact-golang/dbos"

	"github.com/asitha-w/pw-town/internal/api/client"
	"github.com/asitha-w/pw-town/internal/flow"
	"github.com/asitha-w/pw-town/internal/town"
)

// addWatch stores a watch version straight in state (the API path is TestDefs).
func addWatch(t *testing.T, l *liveTown, name string, version int, state, body string) {
	t.Helper()
	_, err := l.srv.Pool.Exec(context.Background(), `insert into town.defs (kind, name, version, body, state, by)
		values ('watch', $1, $2, $3, $4, 'session')`, name, version, body, state)
	if err != nil {
		t.Fatal(err)
	}
}

func tick(t *testing.T, l *liveTown, in flow.WatchTickIn) string {
	t.Helper()
	id, err := l.srv.Core.StartWatch(in)
	if err != nil {
		t.Fatal(err)
	}
	h, err := dbos.RetrieveWorkflow[string](l.srv.Core.F.Ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	run, err := h.GetResult(dbos.WithHandleTimeout(90 * time.Second))
	if err != nil {
		t.Fatalf("tick %s: %v", id, err)
	}
	return run
}

// TestWatchRun: a run's kubectl goes through pw x and is recorded as asked by the run; a trial and a
// tick of one watch never overlap; a run past its timeout is failed and its processes killed; a
// watch cannot use a connection its header does not name.
func TestWatchRun(t *testing.T) {
	l := startLiveTown(t, func(c *town.Config) {
		c.Connections["kube"] = town.Connection{Tool: "kubectl", Context: "kind-x"} // read-only by default
		c.Runners = append(c.Runners, town.Runner{Name: "watcher", Where: "docker", Serves: []string{"watches"},
			ExecutorIDs: []string{"runner-x1"}})
	})
	ctx := context.Background()
	state := func(name string) (ok bool, errText, out string, failures int) {
		var e, o *string
		l.srv.Pool.QueryRow(ctx, `select r.labels->>'outcome' = 'ok', r.body->>'error', r.body->>'output', coalesce((d.live->>'failures')::int, 0)
			from town.record r join town.defs d on d.kind = 'watch' and d.name = r.name and d.state = 'active'
			where r.kind = 'watch' and r.name = $1 and r.labels->>'run' = 'tick' order by r.id desc limit 1`, name).Scan(&ok, &e, &o, &failures)
		if e != nil {
			errText = *e
		}
		if o != nil {
			out = *o
		}
		return
	}

	t.Run("tool call", func(t *testing.T) {
		addWatch(t, l, "pods", 1, "active", "#!/bin/sh\n# pw-watch: pods\n# every: 1m\nkubectl get pods >/dev/null || exit 3\n"+
			`echo '{"key": "shop/web", "summary": "crash looping"}'`+"\n")
		run := tick(t, l, flow.WatchTickIn{Name: "pods", Kind: "tick"})
		if ok, e, out, _ := state("pods"); !ok || !strings.Contains(out, "shop/web") {
			t.Fatalf("last run ok=%v err=%q out=%q", ok, e, out)
		}
		if l.runs() == 0 {
			t.Fatal("the script did not run kubectl")
		}
		var taskState string
		l.srv.Pool.QueryRow(ctx, `select state from town.tasks where id = $1`, run).Scan(&taskState)
		if taskState != "done" {
			t.Fatalf("task %s", taskState)
		}
	})

	t.Run("no overlap", func(t *testing.T) {
		log := filepath.Join(t.TempDir(), "log")
		body := func(v int) string {
			return fmt.Sprintf("#!/bin/sh\n# pw-watch: slow\n# every: %dm\necho start >> %s\nsleep 1\necho end >> %s\n", v, log, log)
		}
		addWatch(t, l, "slow", 1, "active", body(1))
		addWatch(t, l, "slow", 2, "proposed", body(2))
		done := make(chan struct{}, 2)
		for _, in := range []flow.WatchTickIn{{Name: "slow", Kind: "tick"}, {Name: "slow", Kind: "trial", Version: 2}} {
			go func() { tick(t, l, in); done <- struct{}{} }()
		}
		<-done
		<-done
		b, _ := os.ReadFile(log)
		if got := strings.Fields(string(b)); strings.Join(got, " ") != "start end start end" {
			t.Fatalf("runs overlapped: %v", got)
		}
		var trial string
		l.srv.Pool.QueryRow(ctx, `select labels->>'outcome' from town.record where kind = 'watch' and name = 'slow' and labels->>'run' = 'trial'
			and labels->>'version' = '2'`).Scan(&trial)
		if trial != "ok" {
			t.Fatalf("trial ok = %q", trial)
		}
	})

	t.Run("timeout", func(t *testing.T) {
		pids := filepath.Join(t.TempDir(), "pids")
		addWatch(t, l, "hang", 1, "active", fmt.Sprintf("#!/bin/sh\n# pw-watch: hang\n# every: 1m\n# timeout: 2s\nsleep 60 &\necho $! > %s\nwait\n", pids))
		start := time.Now()
		tick(t, l, flow.WatchTickIn{Name: "hang", Kind: "tick"})
		if ok, e, _, failures := state("hang"); ok || !strings.Contains(e, "timed out") || failures != 1 {
			t.Fatalf("ok=%v err=%q failures=%d", ok, e, failures)
		}
		if time.Since(start) > 30*time.Second {
			t.Fatalf("the timeout took %s", time.Since(start))
		}
		b, _ := os.ReadFile(pids)
		pid, _ := strconv.Atoi(strings.TrimSpace(string(b)))
		time.Sleep(200 * time.Millisecond)
		if pid == 0 || syscall.Kill(pid, 0) == nil {
			t.Fatalf("the script's child %d is still alive", pid)
		}
	})
}

// TestWatchThreads: new keys open Threads (with the responder), the same keys only feed them, a key no
// longer printed makes its Thread gone, a failed run changes nothing, a key that comes back is live.
func TestWatchThreads(t *testing.T) {
	l := startLiveTown(t, func(c *town.Config) {
		c.Runners = append(c.Runners, town.Runner{Name: "watcher", Where: "docker", Serves: []string{"watches"}, ExecutorIDs: []string{"runner-x1"}})
	})
	ctx := context.Background()
	out := filepath.Join(t.TempDir(), "out")
	addWatch(t, l, "crash", 1, "active", fmt.Sprintf("#!/bin/sh\n# pw-watch: crash\n# every: 1m\n# respond: \"Find why.\"\ncat %s\n", out))
	run := func(lines ...string) {
		t.Helper()
		os.WriteFile(out, []byte(strings.Join(lines, "\n")+"\n"), 0o644)
		tick(t, l, flow.WatchTickIn{Name: "crash", Kind: "tick"})
	}
	type threadID struct {
		findings int
		gone     bool
		inv      string
	}
	threads := func() map[string]threadID {
		rows, _ := l.srv.Pool.Query(ctx, `select key, findings, gone_at is not null, coalesce(investigation, '') from town.threads where watch = 'crash'`)
		defer rows.Close()
		m := map[string]threadID{}
		for rows.Next() {
			var k string
			var tp threadID
			rows.Scan(&k, &tp.findings, &tp.gone, &tp.inv)
			m[k] = tp
		}
		return m
	}
	a, b := `{"key": "shop/a", "summary": "a crash loops"}`, `{"key": "shop/b", "summary": "b crash loops"}`

	run(a, b)
	got := threads()
	if len(got) != 2 || got["shop/a"].inv == "" || got["shop/b"].inv == got["shop/a"].inv {
		t.Fatalf("first run: %+v", got)
	}
	run(a, b)
	if got := threads(); got["shop/a"].findings != 2 || got["shop/b"].findings != 2 || len(got) != 2 {
		t.Fatalf("same keys again: %+v", got)
	}
	run(a)
	if got := threads(); !got["shop/b"].gone || got["shop/a"].gone {
		t.Fatalf("b gone: %+v", got)
	}
	run("not json")
	if got := threads(); !got["shop/b"].gone || got["shop/a"].findings != 3 {
		t.Fatalf("a failed run changed Threads: %+v", got)
	}
	run(a, b)
	if got := threads(); got["shop/b"].gone || got["shop/b"].findings != 3 {
		t.Fatalf("b back: %+v", got)
	}
	// the watch has its own standing Thread, and its page lists the five runs, the failed one too
	var summary string
	var standing bool
	l.srv.Pool.QueryRow(ctx, `select summary, standing from town.threads where id = 'th-w-crash' and key = 'watch/crash' and watch is null`).Scan(&summary, &standing)
	if !standing || summary != "last run (tick): ok, 2 found, 0 opened, 0 resolved" {
		t.Fatalf("the watch's Thread: standing %v, summary %q", standing, summary)
	}
	p, err := l.srv.ThreadPage(ctx, "th-w-crash")
	if err != nil || len(p.Runs) != 5 || !p.Runs[0].OK || p.Runs[1].OK || p.Runs[1].Error == "" || !strings.Contains(p.Runs[0].Output, "shop/b") || p.Runs[4].Opened != 2 {
		t.Fatalf("runs on the Thread page: %v %+v", err, p.Runs)
	}
	l.srv.Pool.Exec(ctx, `insert into town.watch_runs (id, name, version, kind, ok, at) select 'old-' || g, 'crash', 1, 'tick', true, now() - interval '1 day' from generate_series(1, 30) g`)
	run(a, b)
	var kept int
	l.srv.Pool.QueryRow(ctx, `select count(*) from town.watch_runs where name = 'crash'`).Scan(&kept)
	if kept != flow.KeepRuns {
		t.Fatalf("the history keeps %d runs, want %d", kept, flow.KeepRuns)
	}
	var invs, responders int
	l.srv.Pool.QueryRow(ctx, `select count(*), count(*) filter (where route = 'responder') from town.investigations`).Scan(&invs, &responders)
	if invs != 2 || responders != 2 {
		t.Fatalf("investigations %d (responder %d); want one per opened Thread, routed to the responder", invs, responders)
	}
}

// TestApplyRecovery: the core stops right after intake's transaction commits; a new core
// recovers it and exactly one responder runs per new Thread.
func TestApplyRecovery(t *testing.T) {
	l := startLiveTown(t, func(c *town.Config) {
		c.Runners = append(c.Runners, town.Runner{Name: "watcher", Where: "docker", Serves: []string{"watches"}, ExecutorIDs: []string{"runner-x1"}})
	})
	ctx := context.Background()
	addWatch(t, l, "crash", 1, "active", "#!/bin/sh\n# pw-watch: crash\n# every: 1m\n# respond: \"Find why.\"\n"+
		`echo '{"key": "shop/a", "summary": "a"}'; echo '{"key": "shop/b", "summary": "b"}'`+"\n")
	reached := make(chan struct{})
	l.srv.Core.Hook = func(p string) {
		if p == "applied" {
			close(reached)
			select {} // the core "dies" here: this workflow never goes on in this process
		}
	}
	if _, err := l.srv.Core.StartWatch(flow.WatchTickIn{Name: "crash", Kind: "tick"}); err != nil {
		t.Fatal(err)
	}
	select {
	case <-reached:
	case <-time.After(60 * time.Second):
		t.Fatal("intake never committed")
	}
	l.stop()
	var started int
	l.srv.Pool.QueryRow(ctx, `select count(*) from dbos.workflow_status where name = $1`, flow.WfWork).Scan(&started)
	if started != 0 {
		t.Fatalf("%d investigations started before the stop", started)
	}

	cctx, cancel := context.WithCancel(ctx)
	defer cancel()
	s2, stop2, err := StartCore(cctx, CoreConfig{Dir: l.dir, DatabaseURL: l.dbURL, Version: "test", Log: slog.New(slog.DiscardHandler), Register: registerTest})
	if err != nil {
		t.Fatal(err)
	}
	defer stop2()
	for deadline := time.Now().Add(60 * time.Second); ; time.Sleep(200 * time.Millisecond) {
		// done: each investigation reached its responder step (no runner serves agents here)
		var wfs, rows, done int
		s2.Pool.QueryRow(ctx, `select count(*), count(*) filter (where exists (select 1 from dbos.workflow_status s
			where s.workflow_uuid = w.workflow_uuid || '.respond.1')) from dbos.workflow_status w where name = $1`, flow.WfWork).Scan(&wfs, &done)
		s2.Pool.QueryRow(ctx, `select count(*) from town.investigations`).Scan(&rows)
		if wfs == 2 && rows == 2 && done == 2 {
			break
		}
		if wfs > 2 || rows > 2 {
			t.Fatalf("%d investigation workflows, %d rows: want 2", wfs, rows)
		}
		if time.Now().After(deadline) {
			rs, _ := s2.Pool.Query(ctx, `select workflow_uuid, name, status, coalesce(executor_id,''), coalesce(queue_name,'') from dbos.workflow_status order by created_at`)
			for rs.Next() {
				var a, b, c, d, e string
				rs.Scan(&a, &b, &c, &d, &e)
				t.Log(a, b, c, d, e) // which executor holds what
			}
			rs.Close()
			t.Fatalf("after recovery: %d workflows, %d rows, %d done; want 2", wfs, rows, done)
		}
	}
}

// TestWatchApproval: the trial opens the approval row; a newer proposal withdraws it; approving
// with the grant activates, closes the row and starts the schedule; pause pauses it and a paused
// watch runs no tick; three failures in a row back off (doubling) and advise once.
func TestWatchApproval(t *testing.T) {
	l := startLiveTown(t, func(c *town.Config) {
		c.Runners = append(c.Runners, town.Runner{Name: "watcher", Where: "docker", Serves: []string{"watches"}, ExecutorIDs: []string{"runner-x1"}})
	})
	ctx := context.Background()
	body := func(v int, tail string) string {
		return fmt.Sprintf("#!/bin/sh\n# pw-watch: ok\n# every: %dm\n%s\n", v, tail)
	}
	propose := func(b string) Def {
		var d Def
		if _, err := l.session.Do(ctx, http.MethodPost, "/v1/defs", map[string]string{"body": b}, &d); err != nil {
			t.Fatal(err)
		}
		return d
	}
	trial := func(name string) {
		var res struct {
			Done bool   `json:"done"`
			Tick string `json:"tick"`
		}
		in := map[string]any{"wait": 25}
		for range 6 {
			if _, err := l.session.Do(ctx, http.MethodPost, "/v1/defs/watch/"+name+"/trial", in, &res); err != nil {
				t.Fatal(err)
			}
			if res.Done {
				return
			}
			in["tick"] = res.Tick
		}
		t.Fatal("the trial never finished")
	}
	row := func(key string) string {
		var st string
		l.srv.Pool.QueryRow(ctx, `select state from town.inbox where wait_key = $1`, key).Scan(&st)
		return st
	}
	schedule := func(name string) string {
		ss, err := dbos.ListSchedules(l.srv.Core.F.Ctx)
		if err != nil {
			t.Fatal(err)
		}
		for _, s := range ss {
			if s.ScheduleName == flow.WatchSchedule(name) {
				return string(s.Status)
			}
		}
		return "none"
	}

	propose(body(1, "true"))
	trial("ok")
	if st := row("def:watch/ok@1"); st != "open" {
		t.Fatalf("approval row after the trial: %q", st)
	}
	propose(body(2, "true"))
	if st := row("def:watch/ok@1"); st != "withdrawn" {
		t.Fatalf("approval row of v1 after v2: %q", st)
	}
	trial("ok")
	if _, err := l.session.Do(ctx, http.MethodPost, "/v1/defs/watch/ok/activate", map[string]any{"version": 2}, nil); err != nil {
		t.Fatal(err)
	}
	if st := row("def:watch/ok@2"); st != "replied" {
		t.Fatalf("approval row after approve: %q", st)
	}
	if st := schedule("ok"); !strings.EqualFold(st, "active") {
		t.Fatalf("schedule after approve: %s", st)
	}
	if _, err := l.session.Do(ctx, http.MethodPost, "/v1/defs/watch/ok/pause", nil, nil); err != nil {
		t.Fatal(err)
	}
	if st := schedule("ok"); !strings.EqualFold(st, "paused") {
		t.Fatalf("schedule after pause: %s", st)
	}
	if run := tick(t, l, flow.WatchTickIn{Name: "ok", Kind: "tick"}); run != "" {
		t.Fatalf("a paused watch ran %s", run)
	}

	// backoff: a watch that always fails. Each tick is let past the backoff (its end moved back).
	addWatch(t, l, "bad", 1, "active", "#!/bin/sh\n# pw-watch: bad\n# every: 1m\necho broken >&2\nexit 1\n")
	until := func(at string) {
		l.srv.Pool.Exec(ctx, `update town.defs set live = jsonb_set(live, '{until}', to_jsonb(`+at+`)) where name = 'bad' and live ? 'until'`)
	}
	delays := []int{}
	for range 4 {
		tick(t, l, flow.WatchTickIn{Name: "bad", Kind: "tick"})
		var d int
		l.srv.Pool.QueryRow(ctx, `select coalesce((live->>'delay_s')::int, 0) from town.defs where kind = 'watch' and name = 'bad'`).Scan(&d)
		delays = append(delays, d)
		until("now() - interval '2 hours'")
	}
	if fmt.Sprint(delays) != "[0 0 120 240]" {
		t.Fatalf("delays %v; want [0 0 120 240]", delays)
	}
	until("now() + interval '4 minutes'")
	// the backoff and the last error survive a restart of the core: they are in the database
	l.stop()
	cctx, cancel := context.WithCancel(ctx)
	defer cancel()
	s2, stop2, err := StartCore(cctx, CoreConfig{Dir: l.dir, DatabaseURL: l.dbURL, Version: "test", Log: slog.New(slog.DiscardHandler), Register: registerTest})
	if err != nil {
		t.Fatal(err)
	}
	defer stop2()
	l.srv = s2
	ts2 := httptest.NewServer(s2.Handler())
	defer ts2.Close()
	stok, _ := town.ReadSecret(l.dir, town.TokenFile("session"))
	var wi struct{ State *WatchState }
	if _, err := client.New(ts2.URL, stok).Do(ctx, http.MethodGet, "/v1/defs/watch/bad", nil, &wi); err != nil || wi.State == nil ||
		wi.State.Failures != 4 || wi.State.DelayS != 240 || wi.State.LastError == nil || !strings.Contains(*wi.State.LastError, "broken") {
		t.Fatalf("after a restart: %+v %v", wi.State, err)
	}
	if run := tick(t, l, flow.WatchTickIn{Name: "bad", Kind: "tick"}); run != "" {
		t.Fatal("a tick inside the backoff ran")
	}
	if ps, err := checkWatches(ctx, s2); err != nil || len(ps) != 1 || !strings.Contains(ps[0].Evidence, "4 failures in a row") {
		t.Fatalf("watch-failing: %+v %v", ps, err)
	}
}

// TestWatchStates: a finding's state. The responder runs for a new finding, again when the state
// changed and nothing runs, at most passes times; after the last pass you are given it as a
// direction, once. A state with respond false starts no worker; its notify reaches the inbox once,
// as the kind its action names, and only with one. What a state asked goes when the state changes,
// and when the finding is gone.
func TestWatchStates(t *testing.T) {
	l := startLiveTown(t)
	ctx := context.Background()
	out := filepath.Join(t.TempDir(), "out")
	addWatch(t, l, "prs", 1, "active", fmt.Sprintf("#!/bin/sh\n# pw-watch: prs\n# every: 1m\n# passes: 2\n# respond: \"Make it mergeable.\"\ncat %s\n", out))
	run := func(line string) (invs int, open string) {
		t.Helper()
		os.WriteFile(out, []byte(line+"\n"), 0o644)
		tick(t, l, flow.WatchTickIn{Name: "prs", Kind: "tick"})
		l.srv.Pool.QueryRow(ctx, `select (select count(*) from town.investigations), (select coalesce(string_agg(kind, ','), '')
			from town.inbox where wait_key like 'notice:%' and state = 'open')`).Scan(&invs, &open)
		l.srv.Pool.Exec(ctx, `update town.investigations set outcome = 'answered', closed_at = now() where outcome is null`) // the worker is done
		return
	}
	pr := func(state, extra string) string {
		return fmt.Sprintf(`{"key": "pr/1", "summary": "PR 1", "state": %q%s}`, state, extra)
	}
	merge := `, "respond": false, "notify": "PR 1 is mergeable", "action": "merge"`
	for i, k := range []struct {
		line string
		invs int
		open string
	}{
		{pr("red", ""), 1, ""},          // new: the responder
		{pr("red", ""), 1, ""},          // unchanged: nothing
		{pr("review", ""), 2, ""},       // changed: the second pass
		{pr("red", ""), 2, "direction"}, // changed again, passes used up: it is yours
		{pr("red", ""), 2, "direction"}, // and told once
		{pr("waiting", `, "respond": false, "notify": "PR 1 waits"`), 2, ""}, // a notice that asks nothing; the direction is gone with its state
		{pr("mergeable", merge), 2, "merge"},
		{pr("mergeable", merge), 2, "merge"},
		{"", 2, ""}, // the PR is gone, and the merge with it
	} {
		if invs, open := run(k.line); invs != k.invs || open != k.open {
			t.Fatalf("run %d: %d investigations, open %q; want %d and %q", i+1, invs, open, k.invs, k.open)
		}
	}
	var body, title, state string
	l.srv.Pool.QueryRow(ctx, `select body, title, state from town.inbox where wait_key like 'notice:%:mergeable'`).Scan(&body, &title, &state)
	if body != "PR 1 is mergeable" || title != "Merge: watch prs has a pull request for you" || state != "withdrawn" {
		t.Fatalf("the notice: %q %q %s", title, body, state)
	}
	// semantic ids: the Thread is named by its watch and title, the row by its kind and Thread, and
	// a command names the Thread without th-
	var id string
	l.srv.Pool.QueryRow(ctx, `select id from town.inbox where wait_key like 'notice:%:mergeable'`).Scan(&id)
	var th Thread
	if _, err := l.session.Do(ctx, http.MethodGet, "/v1/threads/prs-pr-1", nil, &th); err != nil || th.ID != "th-prs-pr-1" || id != "merge-prs-pr-1" {
		t.Fatalf("ids: thread %q (%v), row %q", th.ID, err, id)
	}
}
