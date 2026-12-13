package api

import (
	"context"
	"fmt"
	"log/slog"
	"os"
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
	"github.com/asitha-w/pw-town/internal/know"
	"github.com/asitha-w/pw-town/internal/town"
)

var (
	prMark   = regexp.MustCompile(`\[pr:(\d+)\]`)
	goalLine = regexp.MustCompile(`(?m)^Goal: .*$`)
)

// followRunner plays a Work's Mayor turns and workers by the marks in its goal: [pr:N] plans a
// step that holds gh and opens pull request N (gh pr create, which the fake gh answers with its
// URL) and names it in its result, and the judge answers merge; [restart] plans a step that
// restarts a deployment through kp and names no verify read; [approve] is answered with an
// approval; anything else is looked at and answered with nothing to do. It counts each Work's
// planning and judging turns.
func followRunner(t *testing.T, l *liveTown) func(work, kind string) int {
	t.Helper()
	cfg, err := town.Load(l.dir)
	if err != nil {
		t.Fatal(err)
	}
	rtok, _ := town.ReadSecret(l.dir, town.TokenFile("runner"))
	rc := client.New(l.url, rtok)
	var mu sync.Mutex
	turns := map[string]int{}
	step := func(ctx dbos.Context, in flow.StepIn) (flow.StepOut, error) {
		run, _ := dbos.GetWorkflowID(ctx)
		work, _, _ := strings.Cut(run, ".")
		ev := []map[string]string{{"node": "system/shop", "note": "n"}}
		goal := goalLine.FindString(in.Prompt) // the Work's own goal: knowledge of other Works holds their marks too
		switch {
		case in.Kind == "mayor" && strings.HasPrefix(in.Prompt, "Write the plan"):
			mu.Lock()
			turns[work+"/plan"]++
			mu.Unlock()
			st := map[string]any{"id": "A", "do": "agent", "prompt": "look at it"}
			if m := prMark.FindString(goal); m != "" {
				st["prompt"], st["uses"] = m+" open a pull request"+map[bool]string{true: " [then]"}[strings.Contains(goal, "[then]")], []string{"gh"}
			} else if strings.Contains(goal, "[restart]") {
				st["prompt"], st["uses"] = "[restart] restart it", []string{"kp"}
			}
			return result(map[string]any{"plan": map[string]any{"goal": "fix it", "steps": []any{st}}}), nil
		case in.Kind == "mayor":
			mu.Lock()
			turns[work+"/judge"]++
			mu.Unlock()
			v := map[string]any{"verdict": "answer", "action": "none", "answer": "nothing to add: the field is null in every row", "evidence": ev,
				"playbook": map[string]string{"none": "test"}}
			switch {
			case prMark.MatchString(goal):
				v["action"], v["answer"] = "merge", "Merge the pull request: it fixes the drift."
			case strings.Contains(goal, "[approve]"):
				v["action"], v["answer"] = "approval", "Approve the quota bump."
			}
			return result(v), nil
		}
		var claim struct {
			Token string `json:"token"`
		}
		if _, err := rc.Do(ctx, "POST", "/v1/runs/"+run+"/claim", map[string]string{"executor": dbos.GetExecutorID(ctx)}, &claim); err != nil {
			return flow.StepOut{Outcome: "failed", Reason: "claim: " + err.Error()}, nil
		}
		os.MkdirAll(filepath.Join(l.dir, town.WorkDir, town.RunFolder(run, claim.Token, "work")), 0o777)
		w := client.New(l.url, claim.Token)
		call := func(conn string, argv ...string) client.Call {
			var c client.Call
			w.Do(ctx, "POST", "/v1/calls", client.Call{Connection: conn, Tool: argv[0], Argv: argv[1:], Reason: "test"}, &c)
			return c
		}
		switch m := prMark.FindStringSubmatch(in.Prompt); {
		case strings.Contains(in.Prompt, "merged: do this now"):
			mu.Lock()
			turns[work+"/after-merge"]++
			mu.Unlock()
			return finding("applied what merged", 0.9), nil
		case m != nil:
			c := call("gh", "gh", "pr", "create", "--repo", "o/shop", "--head", "b"+m[1], "--base", "main", "--title", "fix", "--body", "fix")
			if c.State != "done" {
				return flow.StepOut{Outcome: "failed", Reason: fmt.Sprintf("pr create: %+v", c)}, nil
			}
			n := 0
			fmt.Sscan(m[1], &n)
			return result(map[string]any{"finding": "opened " + strings.TrimSpace(c.Stdout), "evidence": []map[string]string{{"call": c.ID, "note": "opened"}},
				"confidence": 0.9, "pull_request": map[string]any{"repo": "o/shop", "number": n, "after_merge": map[bool]string{true: "apply what merged"}[strings.Contains(in.Prompt, "[then]")]}}), nil
		case strings.Contains(in.Prompt, "[restart]"):
			c := call("kp", "kubectl", "rollout", "restart", "deploy/web")
			return finding("restart: "+c.State, 0.9), nil
		}
		return finding("nothing to add", 0.9), nil
	}
	f, err := flow.Launch(context.Background(), flow.Options{ExecutorID: "follow-steps", DatabaseURL: l.dbURL,
		Listen: slices.DeleteFunc(flow.QueuesOf(cfg), func(q string) bool { return !strings.HasPrefix(q, "agents") }), Town: cfg,
		Logger: slog.New(slog.DiscardHandler), Register: func(d dbos.Context) { dbos.RegisterWorkflow(d, step, dbos.WithWorkflowName(flow.WfAgent)) }})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(f.Shutdown)
	return func(work, kind string) int {
		mu.Lock()
		defer mu.Unlock()
		return turns[work+"/"+kind]
	}
}

// TestFollowingThrough: a finding answered with nothing to do is settled and starts no Work while
// the watch prints it unchanged, and starts one when its details change. A Work that opened a pull
// request follows it with brokered reads, its merge item closes by itself when it merges, and it
// ends verified when its finding goes, with no reply from anyone; a finding that comes back after
// that is a miss. A pull request closed unmerged ends its Work and lowers its playbook's level. A
// pull request nobody merges is told once more and the Work never ends for silence. A change with
// no proof counts neither way. A reviewed one-step playbook runs with no planning turn. A Work
// recorded before the patch "follow", parked in the old done wait, still ends on done.
func TestFollowingThrough(t *testing.T) {
	l := startLiveTown(t, func(c *town.Config) {
		c.Connections = map[string]town.Connection{"gh": {Tool: "gh", Changes: "propose"},
			"kp":   {Tool: "kubectl", Context: "kind-x", Changes: "propose", Never: []string{"kubectl delete"}},
			"kube": {Tool: "kubectl", Context: "kind-x"}}
		c.Follow.Every, c.Follow.TellAfter, c.Follow.CameBack = town.Duration(time.Second), town.Duration(12*time.Second), town.Duration(time.Hour)
		c.Levels.FinishAfter = 2
	})
	ctx, pool := context.Background(), l.srv.Pool
	pool.Exec(ctx, `insert into knowledge.nodes (id, type, title, updated_by) values ('system/shop', 'system', 'shop', 'test')`)
	bin := filepath.Dir(l.count)
	os.WriteFile(filepath.Join(bin, "gh"), []byte(`#!/bin/sh
case "$1 $2" in
"pr create") n=""; p=""; for a in "$@"; do [ "$p" = "--head" ] && n=${a#b}; p=$a; done; echo "https://github.com/o/shop/pull/$n" ;;
"pr view") cat "`+bin+`/pr-$3.json" ;;
*) echo "gh $*" ;;
esac
`), 0o755)
	prState := func(n int, state string) {
		os.WriteFile(filepath.Join(bin, fmt.Sprintf("pr-%d.json", n)), []byte(`{"state": "`+state+`"}`), 0o644)
	}
	book := func(slug, title string, steps ...map[string]any) string {
		var st []any
		for _, s := range steps {
			st = append(st, s)
		}
		if _, err := know.Create(ctx, pool, know.Human, client.KnowNew{Type: "playbook", Slug: slug, Title: title, State: title + ".",
			Fields: map[string]any{"goal": "it is fixed", "when": strings.ToLower(title), "steps": st}}); err != nil {
			t.Fatal(err)
		}
		if err := know.Review(ctx, pool, "playbook/"+slug, true); err != nil {
			t.Fatal(err)
		}
		return "playbook/" + slug
	}
	level := func(pb string) client.Level {
		lv, err := flow.Standing(ctx, pool, l.srv.Town, pb, "")
		if err != nil {
			t.Fatal(err)
		}
		return lv
	}
	two := []map[string]any{{"id": "A", "task": "fix it"}, {"id": "B", "task": "check it"}}
	turns := followRunner(t, l)
	out := map[string]string{}
	watchOf := func(name string) func(lines ...string) {
		if out[name] == "" {
			out[name] = filepath.Join(t.TempDir(), "out")
			os.WriteFile(out[name], nil, 0o644)
			addWatch(t, l, name, 1, "active", fmt.Sprintf("#!/bin/sh\n# pw-watch: %s\n# every: 1m\ncat %s\n", name, out[name]))
		}
		return func(lines ...string) {
			os.WriteFile(out[name], []byte(strings.Join(lines, "\n")+"\n"), 0o644)
			tick(t, l, flow.WatchTickIn{Name: name, Kind: "tick"})
		}
	}
	liveOf := func(key string) string {
		var id string
		pool.QueryRow(ctx, `select id from town.work where key = $1`, key).Scan(&id)
		return id
	}
	works := func(key string) int {
		return records(t, l, `kind = 'work' and name = $1`, key) + map[bool]int{true: 1}[liveOf(key) != ""]
	}
	itemOf := func(work string) []client.Wait {
		return slices.DeleteFunc(waits(t, l), func(w client.Wait) bool { return w.Work != work })
	}

	t.Run("a finding answered with nothing to do is settled until its details change", func(t *testing.T) {
		run := watchOf("nulls")
		run(`{"key": "nulls/field-x", "summary": "the field x is null"}`)
		first := liveOf("nulls/field-x")
		if o := awaitWork(t, l, first); o.Outcome != "answered" || o.Closed != "" {
			t.Fatalf("%+v", o)
		}
		run(`{"key": "nulls/field-x", "summary": "the field x is null"}`)
		run(`{"key": "nulls/field-x", "summary": "the field x is null"}`)
		if n := works("nulls/field-x"); n != 1 || turns(first, "plan") != 1 {
			t.Fatalf("the settled finding started %d Works, or a model ran again (%d plans)", n, turns(first, "plan"))
		}
		if records(t, l, `kind = 'watch' and name = 'nulls' and (measures->>'settled')::int = 1`) != 2 {
			t.Fatal("the runs did not count the settled finding")
		}
		h, err := l.srv.Hall(ctx)
		if err != nil || len(h.Settled) != 1 || h.Settled[0].Key != "nulls/field-x" || !strings.Contains(h.Settled[0].Answer, "null in every row") ||
			h.Settled[0].Seen != 2 {
			t.Fatalf("the hall's settled: %+v %v", h.Settled, err)
		}
		run(`{"key": "nulls/field-x", "summary": "the field x is null", "details": {"rows": 3}}`)
		second := liveOf("nulls/field-x")
		if second == "" || second == first {
			t.Fatal("changed details started no Work")
		}
		if st := workState(t, l, second); fmt.Sprint(st["came_back"]) != "<nil>" {
			t.Fatalf("a Work after an answer (not verified) came back: %v", st)
		}
		awaitWork(t, l, second)
		run() // gone: the settled row goes with it
		if records(t, l, `kind = 'watch' and name = 'nulls' and (measures->>'settled')::int > 0 and at > now() - interval '2 seconds'`) != 0 ||
			l.srv.Pool.QueryRow(ctx, `select 1 from town.settled where key = 'nulls/field-x'`).Scan(new(int)) == nil {
			t.Fatal("a finding the watch stopped printing is still settled")
		}
	})

	pbDrift := book("drift", "Shop config drift", two...)
	var verified string
	t.Run("a pull request is followed to a verified end, and its merge item closes by itself", func(t *testing.T) {
		run := watchOf("drift")
		prState(12, "OPEN")
		run(`{"key": "drift/a", "summary": "shop config drift a [pr:12]"}`)
		verified = liveOf("drift/a")
		wt := awaitWait(t, l, verified, "Pull request 12 on o/shop waits for your review")
		if !slices.Equal(wt.Options, []string{"again"}) {
			t.Fatalf("the merge item: %+v", wt)
		}
		eventually(t, 20*time.Second, "a brokered read of the pull request, at level look", func() bool {
			return records(t, l, `kind = 'call' and name = 'work' and work = $1 and labels->>'change' = 'no' and body->>'argv' like '%pr", "view%'`, verified) > 0
		})
		h, _ := l.srv.Hall(ctx)
		if i := slices.IndexFunc(h.Works, func(w client.WorkRow) bool { return w.Ref == verified }); i < 0 || h.Works[i].Follow == nil ||
			!strings.HasPrefix(h.Works[i].Follow.Words(time.Now()), "waiting for pull request 12 on o/shop to merge, checked ") {
			t.Fatalf("what it waits on: %+v", h.Works)
		}
		prState(12, "MERGED")
		eventually(t, 20*time.Second, "the merge item closes by itself", func() bool { return len(itemOf(verified)) == 0 })
		eventually(t, 20*time.Second, "merged, waiting for the finding to clear", func() bool {
			h, _ := l.srv.Hall(ctx)
			i := slices.IndexFunc(h.Works, func(w client.WorkRow) bool { return w.Ref == verified })
			return i >= 0 && h.Works[i].Follow != nil && h.Works[i].Follow.Words(time.Now()) == "merged, waiting for the finding to clear"
		})
		run() // the finding goes
		o := awaitWork(t, l, verified)
		if o.Outcome != "verified" || o.Closed != "gone" {
			t.Fatalf("%+v", o)
		}
		if records(t, l, `kind = 'work' and work = $1 and labels->>'pull_request' = 'o/shop#12' and labels->>'outcome' = 'verified'
			and (measures->>'asks')::int = 1`, verified) != 1 || records(t, l, `kind = 'control' and work = $1`, verified) != 0 {
			var labels, measures map[string]any
			pool.QueryRow(ctx, `select labels, measures from town.record where kind = 'work' and work = $1`, verified).Scan(&labels, &measures)
			t.Fatalf("the record does not say verified at a pull request, or someone replied: %v %v", labels, measures)
		}
		if lv := level(pbDrift); lv.Good != 1 {
			t.Fatalf("a verified Work did not count: %+v", lv)
		}
	})

	t.Run("after the merge, the step the playbook has next runs, then the proof", func(t *testing.T) {
		book("pool", "Shop pool too small", two...)
		prState(15, "MERGED")
		run := watchOf("pool")
		run(`{"key": "pool/a", "summary": "shop pool too small [pr:15] [then]"}`)
		id := liveOf("pool/a")
		eventually(t, 30*time.Second, "the step after the merge ran", func() bool { return turns(id, "after-merge") == 1 })
		run()
		if o := awaitWork(t, l, id); o.Outcome != "verified" || len(itemOf(id)) != 0 {
			t.Fatalf("%+v", o)
		}
	})

	t.Run("a finding back after a verified end is a miss", func(t *testing.T) {
		watchOf("drift")(`{"key": "drift/a", "summary": "shop config drift a [pr:12]"}`) // the details its Work fixed
		back := liveOf("drift/a")
		if back == "" || fmt.Sprint(workState(t, l, back)["came_back"]) == "<nil>" {
			t.Fatalf("no Work came back: %q %v", back, workState(t, l, back))
		}
		if records(t, l, `kind = 'miss' and name = 'came-back' and work = $1 and labels->>'playbook' = $2`, verified, pbDrift) != 1 {
			t.Fatal("no miss for the verified Work's playbook")
		}
		if lv := level(pbDrift); lv.Misses != 1 || lv.Level != "look" {
			t.Fatalf("after the finding came back: %+v", lv)
		}
		// the Work that came back is given the earlier Work's node, which shows its milestones
		ledger := func(id string) (string, string) {
			var short string
			pool.QueryRow(ctx, `select town.id_of('work', $1)`, id).Scan(&short)
			es, _ := know.Entries(ctx, pool, "work/"+short, "log", 0)
			var lines []string
			for _, e := range es {
				lines = append(lines, e.Text)
			}
			return "work/" + short, strings.Join(lines, "\n")
		}
		earlier, said := ledger(verified)
		var nodes []string
		pool.QueryRow(ctx, `select nodes from town.work where id = $1`, back).Scan(&nodes)
		if len(nodes) == 0 || nodes[0] != earlier {
			t.Fatalf("the Work that came back does not read %s first: %v", earlier, nodes)
		}
		for _, want := range []string{"started from watch drift", "planned:", "following pull request", "ended verified"} {
			if !strings.Contains(said, want) {
				t.Errorf("%s lacks %q:\n%s", earlier, want, said)
			}
		}
		node, said := ledger(back)
		eventually(t, 10*time.Second, "the node from its start", func() bool {
			node, said = ledger(back)
			return strings.Contains(said, "started") && strings.Contains(said, "read first: "+earlier)
		})
		if err := post(ctx, l.session, "/v1/work/"+back+"/stop", nil, nil); err != nil {
			t.Fatal(err)
		}
		if n, _ := know.Get(ctx, pool, node); n == nil || n.Fields["stage"] != "done" {
			t.Fatalf("a stopped Work's node: %+v", n)
		}
		if _, said = ledger(back); !strings.Contains(said, "ended stopped") {
			t.Fatalf("a stopped Work left no end on its node:\n%s", said)
		}
	})

	t.Run("a pull request closed unmerged ends the Work and lowers the level", func(t *testing.T) {
		pb := book("cert", "Expiring shop certificate", two...)
		prState(13, "OPEN")
		watchOf("cert")(`{"key": "cert/a", "summary": "expiring shop certificate a [pr:13]"}`)
		id := liveOf("cert/a")
		awaitWait(t, l, id, "Pull request 13")
		prState(13, "CLOSED")
		if o := awaitWork(t, l, id); o.Outcome != "answered" || o.Closed != "unmerged" {
			t.Fatalf("%+v", o)
		}
		if lv := level(pb); lv.Level != "look" || lv.Misses != 1 || records(t, l, `kind = 'miss' and name = 'unmerged' and work = $1`, id) != 1 {
			t.Fatalf("after a pull request closed unmerged: %+v", lv)
		}
		if len(itemOf(id)) != 0 {
			t.Fatal("its merge item stayed")
		}
		if pool.QueryRow(ctx, `select 1 from town.settled where key = 'cert/a' and work = $1`, id).Scan(new(int)) != nil {
			t.Fatal("a finding whose pull request was refused did not settle")
		}
		if pool.QueryRow(ctx, `select 1 from town.settled where key = 'drift/a'`).Scan(new(int)) == nil {
			t.Fatal("a finding whose Work carried a change settled")
		}
	})

	t.Run("a pull request nobody merges is told once more and the Work does not end", func(t *testing.T) {
		book("quota", "Shop quota too low", two...)
		prState(14, "OPEN")
		watchOf("quota")(`{"key": "quota/a", "summary": "shop quota too low a [pr:14]"}`)
		id := liveOf("quota/a")
		first := awaitWait(t, l, id, "Pull request 14 on o/shop waits")
		again := awaitWait(t, l, id, "has waited for your review for more than 12s")
		time.Sleep(3 * time.Second)
		if again.Item == first.Item || len(itemOf(id)) != 1 || liveOf("quota/a") != id || records(t, l, `kind = 'work' and work = $1`, id) != 0 {
			t.Fatalf("after tell_after: %+v", itemOf(id))
		}
		post(ctx, l.session, "/v1/work/"+id+"/stop", nil, nil)
	})

	t.Run("a change with no proof counts neither way", func(t *testing.T) {
		pb := book("web", "Web deployment stuck", two...)
		id, _ := ask(t, l, "web deployment stuck [restart]")
		if o := awaitWork(t, l, id); o.Outcome != "answered" || o.Closed != "unverified" {
			t.Fatalf("%+v", o)
		}
		if lv := level(pb); lv.Good != 0 || lv.Misses != 0 || records(t, l, `kind = 'work' and work = $1 and labels->>'changed' = 'yes'`, id) != 1 {
			t.Fatalf("an unverified change counted: %+v", lv)
		}
	})

	t.Run("a reviewed one-step playbook runs with no planning turn", func(t *testing.T) {
		book("disk", "Disk full on a node", map[string]any{"id": "look", "task": "look at the disk", "uses": []any{"kube"}})
		id, _ := ask(t, l, "disk full on a node")
		if o := awaitWork(t, l, id); o.Outcome != "answered" {
			t.Fatalf("%+v", o)
		}
		if turns(id, "plan") != 0 || turns(id, "judge") != 1 {
			t.Fatalf("plans %d, judges %d: want 0 and 1", turns(id, "plan"), turns(id, "judge"))
		}
	})

	t.Run("a Work parked in the old done wait still ends on done", func(t *testing.T) {
		flow.PatchFollow = false
		t.Cleanup(func() { flow.PatchFollow = true })
		id, _ := ask(t, l, "may we bump the quota [approve]")
		awaitWait(t, l, id, "Reply done when it is done")
		flow.PatchFollow = true
		l.restart(t)
		wt := awaitWait(t, l, id, "Reply done when it is done")
		if err := reply(l, wt.Item, "done"); err != nil {
			t.Fatal(err)
		}
		if o := awaitWork(t, l, id); o.Outcome != "answered" || o.Closed != "done" {
			t.Fatalf("%+v", o)
		}
	})
}
