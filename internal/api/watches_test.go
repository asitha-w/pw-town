package api

import (
	"context"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/dbos-inc/dbos-transact-golang/dbos"

	"github.com/asitha-w/pw-town/internal/api/client"
	"github.com/asitha-w/pw-town/internal/flow"
	"github.com/asitha-w/pw-town/internal/town"
)

// TestWatches: a watch's script and what its runs do. Its pw x kubectl is recorded as the run's
// call. New findings start Works (respond: false, so each waits on the overseer), the same ones
// again are news to them, one no longer printed ends its Work, a failed run changes nothing, and
// a burst becomes one flood Work. Three failures in a
// row back the watch off and a tick in backoff runs nothing; a paused watch runs nothing and its
// Works wait on. A proposal waits for the overseer: a new version withdraws the older one's, an
// approval makes it active, a rejection rejected; through the CLI, pw define proposes and tries a
// watch and pw reply <item> approve makes it active.
func TestWatches(t *testing.T) {
	l := startLiveTown(t)
	ctx, pool := context.Background(), l.srv.Pool
	out := filepath.Join(t.TempDir(), "out")
	print := func(keys ...string) {
		var b strings.Builder
		for _, k := range keys {
			fmt.Fprintf(&b, `{"key": "pods/%s", "summary": "%s crash loops", "respond": false}`+"\n", k, k)
		}
		os.WriteFile(out, []byte(b.String()), 0o644)
	}
	works := func() map[string]string {
		rows, _ := pool.Query(ctx, `select key, id from town.work where watch = 'pods'`)
		m := map[string]string{}
		for rows.Next() {
			var k, id string
			rows.Scan(&k, &id)
			m[k] = id
		}
		rows.Close()
		return m
	}
	addWatch(t, l, "pods", 1, "active", fmt.Sprintf("#!/bin/sh\n# pw-watch: pods\n# every: 1m\nPW_TOWN=%s %s x kubectl get pods >/dev/null || exit 3\n"+
		"test -s %s.fail && exit 1\ncat %s\n", l.dir, pwBinary(t), out, out))

	t.Run("findings become Works and news", func(t *testing.T) {
		print("a", "b")
		run := tick(t, l, flow.WatchTickIn{Name: "pods", Kind: "tick"})
		if l.runs() == 0 || records(t, l, `kind = 'call' and run = $1`, run) != 1 {
			t.Fatalf("the script's kubectl: %d runs, %d call records of %s", l.runs(), records(t, l, `kind = 'call'`), run)
		}
		ws := works()
		if len(ws) != 2 {
			t.Fatalf("works %v", ws)
		}
		awaitWait(t, l, ws["pods/a"], "a crash loops")
		tick(t, l, flow.WatchTickIn{Name: "pods", Kind: "tick"})
		eventually(t, 30*time.Second, "news reaches both Works", func() bool {
			for _, id := range ws {
				if n, _ := workState(t, l, id)["news"].(map[string]any); n["seen"] != float64(1) {
					return false
				}
			}
			return true
		})
		print("a")
		tick(t, l, flow.WatchTickIn{Name: "pods", Kind: "tick"})
		if o := awaitWork(t, l, ws["pods/b"]); o.Outcome != "unanswered" || o.Reason != "gone" {
			t.Fatalf("a finding gone: %+v", o)
		}
		os.WriteFile(out+".fail", []byte("x"), 0o644)
		tick(t, l, flow.WatchTickIn{Name: "pods", Kind: "tick"})
		os.Remove(out + ".fail")
		if got := works(); len(got) != 1 || got["pods/a"] != ws["pods/a"] {
			t.Fatalf("after a failed run: %v", got)
		}
	})

	t.Run("a burst is one flood Work", func(t *testing.T) {
		keys := []string{"a"}
		for i := range 20 {
			keys = append(keys, fmt.Sprint("burst-", i))
		}
		print(keys...)
		tick(t, l, flow.WatchTickIn{Name: "pods", Kind: "tick"})
		ws := works()
		if len(ws) != 2 || ws["pods/flood"] == "" {
			t.Fatalf("after a burst of 20: %v", ws)
		}
		tick(t, l, flow.WatchTickIn{Name: "pods", Kind: "tick"})
		eventually(t, 30*time.Second, "the flood Work hears the burst again", func() bool {
			n, _ := workState(t, l, ws["pods/flood"])["news"].(map[string]any)
			return n["seen"] == float64(1)
		})
		print("a")
		tick(t, l, flow.WatchTickIn{Name: "pods", Kind: "tick"})
		if o := awaitWork(t, l, ws["pods/flood"]); o.Reason != "gone" {
			t.Fatalf("the flood ended: %+v", o)
		}
	})

	t.Run("backoff and pause", func(t *testing.T) {
		addWatch(t, l, "bad", 1, "active", "#!/bin/sh\n# pw-watch: bad\n# every: 1m\nexit 1\n")
		for range 3 {
			if tick(t, l, flow.WatchTickIn{Name: "bad", Kind: "tick"}) == "" {
				t.Fatal("a failing watch was skipped before its backoff")
			}
		}
		var failures, delay int
		pool.QueryRow(ctx, `select (live->>'failures')::int, (live->>'delay_s')::int from town.defs where kind = 'watch' and name = 'bad'`).Scan(&failures, &delay)
		if failures != 3 || delay != int(flow.Backoff(time.Minute, 3).Seconds()) || tick(t, l, flow.WatchTickIn{Name: "bad", Kind: "tick"}) != "" {
			t.Fatalf("backoff: %d failures, %ds", failures, delay)
		}
		if err := post(ctx, l.session, "/v1/defs/watch/pods/pause", map[string]string{"reason": "noisy"}, nil); err != nil {
			t.Fatal(err)
		}
		if tick(t, l, flow.WatchTickIn{Name: "pods", Kind: "tick"}) != "" {
			t.Fatal("a paused watch ran")
		}
		if got := works(); len(got) != 1 {
			t.Fatalf("a paused watch's Works: %v", got)
		}
		if err := post(ctx, l.session, "/v1/defs/watch/pods/resume", nil, nil); err != nil {
			t.Fatal(err)
		}
		if tick(t, l, flow.WatchTickIn{Name: "pods", Kind: "tick"}) == "" {
			t.Fatal("a resumed watch did not run")
		}
		if n := records(t, l, `kind = 'control' and name in ('pause', 'resume') and run = 'watch:pods' and labels->>'outcome' = 'done'`); n != 2 {
			t.Fatalf("control records of pause and resume: %d", n)
		}
	})

	t.Run("a proposal's states", func(t *testing.T) {
		body := func(v int) string { return fmt.Sprintf("#!/bin/sh\n# pw-watch: disk\n# every: %dm\necho\n", v) }
		propose := func(name, body string) {
			if err := post(ctx, l.session, "/v1/defs", map[string]string{"kind": "watch", "body": body}, nil); err != nil {
				t.Fatal(err)
			}
			if err := post(ctx, l.session, "/v1/defs/watch/"+name+"/trial", map[string]int{"wait": 25}, nil); err != nil {
				t.Fatal(err)
			}
		}
		state := func(name string, v int) string {
			var s string
			pool.QueryRow(ctx, `select state from town.defs where kind = 'watch' and name = $1 and version = $2`, name, v).Scan(&s)
			return s
		}
		proposal := func(name string, v int) (client.Wait, bool) {
			for _, w := range l.srv.Core.Waits.Of(flow.ProposalID("watch", name, v)) {
				return w, true
			}
			return client.Wait{}, false
		}
		propose("disk", body(1))
		eventually(t, 30*time.Second, "v1 is proposed to the overseer", func() bool { _, ok := proposal("disk", 1); return ok })
		w1, _ := proposal("disk", 1)
		if !slices.Equal(w1.Options, []string{"approve", "reject"}) || !strings.Contains(w1.Question, "Approve the watch disk") {
			t.Fatalf("the proposal: %+v", w1)
		}
		propose("disk", body(2))
		eventually(t, 30*time.Second, "v2 is proposed and v1 withdrawn", func() bool {
			_, two := proposal("disk", 2)
			_, one := proposal("disk", 1)
			return two && !one && state("disk", 1) == "retired"
		})
		if err := reply(l, w1.Item, "approve"); status(t, err) != http.StatusConflict {
			t.Fatalf("approving a withdrawn version: %v", err)
		}
		w2, _ := proposal("disk", 2)
		if err := reply(l, w2.Item, "approve"); err != nil {
			t.Fatal(err)
		}
		eventually(t, 30*time.Second, "v2 is active", func() bool { return state("disk", 2) == "active" })

		propose("noise", strings.ReplaceAll(body(1), "disk", "noise"))
		eventually(t, 30*time.Second, "noise is proposed", func() bool { _, ok := proposal("noise", 1); return ok })
		if err := post(ctx, l.session, "/v1/defs/watch/noise/reject", nil, nil); err != nil {
			t.Fatal(err)
		}
		eventually(t, 30*time.Second, "noise is rejected and its proposal gone", func() bool {
			_, open := proposal("noise", 1)
			return !open && state("noise", 1) == "rejected"
		})
		propose("quiet", strings.ReplaceAll(body(1), "disk", "quiet"))
		eventually(t, 30*time.Second, "quiet is proposed", func() bool { _, ok := proposal("quiet", 1); return ok })
		if err := post(ctx, l.session, "/v1/defs/watch/quiet/activate", map[string]int{"version": 1}, nil); err != nil {
			t.Fatal(err)
		}
		eventually(t, 30*time.Second, "quiet is active and its proposal gone", func() bool {
			_, open := proposal("quiet", 1)
			return !open && state("quiet", 1) == "active"
		})
		if n := records(t, l, `kind = 'control' and ((name = 'reject' and run = 'watch:noise') or (name = 'approve' and run = 'watch:quiet')) and labels->>'outcome' = 'done'`); n != 2 {
			t.Fatalf("control records of the rejection and the approval: %d", n)
		}
	})

	t.Run("pw define, then pw reply approve", func(t *testing.T) {
		dir := t.TempDir()
		tok, _ := town.ReadSecret(l.dir, town.TokenFile("session"))
		pw := func(args ...string) string {
			t.Helper()
			c := exec.Command(pwBinary(t), args...)
			c.Dir, c.Env = dir, append(os.Environ(), "PW_TOKEN="+tok, "PW_CORE_URL="+l.url)
			out, err := c.CombinedOutput()
			if err != nil {
				t.Fatalf("pw %v: %v\n%s", args, err, out)
			}
			return string(out)
		}
		os.WriteFile(filepath.Join(dir, "cli.sh"), []byte("#!/bin/sh\n# pw-watch: cli\n# every: 5m\necho\n"), 0o644)
		out := pw("define", "cli.sh")
		m := regexp.MustCompile(`approval asked: pw reply (item-[0-9]+) approve`).FindStringSubmatch(out)
		if !regexp.MustCompile(`proposed watch-[0-9]+ \(watch cli\) v1\ntrying it once\.\.\.\nok, nothing found`).MatchString(out) || m == nil {
			t.Fatalf("pw define:\n%s", out)
		}
		if out := pw("reply", m[1], "approve"); out != "replied to "+m[1]+"\n" {
			t.Fatalf("pw reply: %q", out)
		}
		// its state is committed before its schedule follows (SyncSchedules): pw show has both in the end
		eventually(t, 30*time.Second, "cli is active on its schedule", func() bool {
			show := pw("show", "cli")
			return strings.Contains(pw("list", "watch"), " cli ") && strings.Contains(show, "v1   active") && strings.Contains(show, "active · every 5m")
		})
	})
}

// Two schedule syncs at once: one that read the watches before a second was activated does not
// delete the schedule the later sync made for it.
func TestSyncSchedulesTakeTurns(t *testing.T) {
	l := startLiveTown(t)
	ctx := context.Background()
	body := func(n string) string { return "#!/bin/sh\n# pw-watch: " + n + "\n# every: 5m\necho\n" }
	addWatch(t, l, "first", 1, "active", body("first"))
	addWatch(t, l, "second", 1, "proposed", body("second"))
	read := make(chan struct{})
	var once sync.Once
	l.srv.Core.Hook = func(p string) {
		if p == "schedules-read" {
			once.Do(func() { close(read); time.Sleep(2 * time.Second) }) // the first sync, between its read and its deletes
		}
	}
	done := make(chan error, 1)
	go func() { done <- l.srv.Core.SyncSchedules(ctx) }()
	<-read
	if _, err := l.srv.Pool.Exec(ctx, `update town.defs set state = 'active' where kind = 'watch' and name = 'second'`); err != nil {
		t.Fatal(err)
	}
	if err := l.srv.Core.SyncSchedules(ctx); err != nil {
		t.Fatal(err)
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	all, err := dbos.ListSchedules(l.srv.Core.F.Ctx)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.ContainsFunc(all, func(s dbos.WorkflowSchedule) bool { return s.ScheduleName == flow.WatchSchedule("second") }) {
		t.Fatalf("the active watch second has no schedule: %+v", all)
	}
}
