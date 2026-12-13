package api

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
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

// scene is how the fake agents of one Work behave: its tag [s:<name>] is in its ask, so in every
// prompt of its runs. The Mayor plans one step A; judge gives each judge turn's verdict (nil, or a
// nil verdict: answer none); work runs a worker (nil: a finding with a $0.01 cost).
type scene struct {
	judge    func(prompt string, n int) map[string]any
	playbook string // the plan's step names it, as a step that is part of a playbook
	work     func(ctx dbos.Context, in flow.StepIn, tok, rc *client.Client) flow.StepOut

	mu     sync.Mutex
	plans  []string // the plan prompts
	judges []string // the judge prompts
	runs   []string // the worker runs' prompts
}

func (sc *scene) seen() (plans, judges, runs []string) {
	sc.mu.Lock()
	defer sc.mu.Unlock()
	return slices.Clone(sc.plans), slices.Clone(sc.judges), slices.Clone(sc.runs)
}

var sceneTag = regexp.MustCompile(`\[s:([a-z0-9-]+)\]`)

// answerTurn is a judge's answer with an action (none, or one the overseer acts on).
func answerTurn(text, action string) map[string]any {
	return map[string]any{"verdict": "answer", "action": action, "answer": text,
		"evidence": []map[string]string{{"node": "system/shop", "note": "n"}}, "playbook": map[string]string{"none": "a test"}}
}

// fakeAgents is a runner process serving the agents queues whose agent workflow plays the scenes.
// Every run claims its token first, as a real runner does.
func fakeAgents(t *testing.T, l *liveTown, scenes map[string]*scene) {
	t.Helper()
	cfg, err := town.Load(l.dir)
	if err != nil {
		t.Fatal(err)
	}
	rtok, _ := town.ReadSecret(l.dir, town.TokenFile("runner"))
	rc := client.New(l.url, rtok)
	step := func(ctx dbos.Context, in flow.StepIn) (flow.StepOut, error) {
		m := sceneTag.FindStringSubmatch(in.Prompt)
		if m == nil || scenes[m[1]] == nil {
			return flow.StepOut{Outcome: "failed", Reason: "no scene"}, nil
		}
		sc, tag := scenes[m[1]], m[0]
		var claim struct {
			Token string `json:"token"`
		}
		if _, err := rc.Do(ctx, "POST", "/v1/runs/"+in.Run+"/claim", map[string]string{"executor": dbos.GetExecutorID(ctx)}, &claim); err != nil {
			return flow.StepOut{Outcome: "failed", Reason: "claim: " + err.Error()}, nil
		}
		tok := client.New(l.url, claim.Token)
		sc.mu.Lock()
		switch {
		case in.Kind == "mayor" && strings.HasPrefix(in.Prompt, "Write the plan"):
			sc.plans = append(sc.plans, in.Prompt)
			sc.mu.Unlock()
			return result(map[string]any{"plan": map[string]any{"goal": tag + " goal",
				"steps": []map[string]any{{"id": "A", "do": "agent", "prompt": tag + " look", "playbook": sc.playbook}}}}), nil
		case in.Kind == "mayor":
			n := len(sc.judges)
			sc.judges = append(sc.judges, in.Prompt)
			sc.mu.Unlock()
			var v map[string]any
			if sc.judge != nil {
				v = sc.judge(in.Prompt, n)
			}
			if v == nil {
				v = answerTurn("done", "none")
			}
			return result(v), nil
		}
		sc.runs = append(sc.runs, in.Prompt)
		sc.mu.Unlock()
		if sc.work != nil {
			return sc.work(ctx, in, tok, rc), nil
		}
		rc.Do(ctx, "POST", "/v1/runs/"+in.Run+"/usage", map[string]any{"model": "m", "cost_usd": 0.01}, nil)
		return finding("looked", 0.9), nil
	}
	f, err := flow.Launch(context.Background(), flow.Options{ExecutorID: "fake-agents", DatabaseURL: l.dbURL,
		Listen: slices.DeleteFunc(flow.QueuesOf(cfg), func(q string) bool { return !strings.HasPrefix(q, "agents") }), Town: cfg,
		Logger: slog.New(slog.DiscardHandler), Register: func(d dbos.Context) { dbos.RegisterWorkflow(d, step, dbos.WithWorkflowName(flow.WfAgent)) }})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(f.Shutdown)
}

// ask starts a Work on the overseer's ask and returns its workflow id and readable id.
func ask(t *testing.T, l *liveTown, q string) (string, string) {
	t.Helper()
	var w client.Work
	if err := post(context.Background(), l.session, "/v1/work", map[string]any{"ask": q}, &w); err != nil {
		t.Fatal(err)
	}
	return w.Ref, w.ID
}

// untilCancelled is a worker that runs until the core says its run is over, as a real runner
// learns it at its progress posts, and then fails cancelled.
func untilCancelled(ctx dbos.Context, run string, rc *client.Client) flow.StepOut {
	for range 600 {
		var st map[string]string
		if _, err := rc.Do(ctx, "POST", "/v1/runs/"+run+"/progress", map[string]any{"last": "waiting"}, &st); err == nil && st["state"] == "failed" {
			return flow.StepOut{Outcome: "failed", Reason: st["fail_reason"]}
		}
		time.Sleep(100 * time.Millisecond)
	}
	return flow.StepOut{Outcome: "failed", Reason: "never cancelled"}
}

// eventually fails the test unless cond holds within d.
func eventually(t *testing.T, d time.Duration, what string, cond func() bool) {
	t.Helper()
	for deadline := time.Now().Add(d); !cond(); time.Sleep(100 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatalf("never: %s", what)
		}
	}
}

func records(t *testing.T, l *liveTown, where string, args ...any) int {
	t.Helper()
	var n int
	if err := l.srv.Pool.QueryRow(context.Background(), `select count(*) from town.record where `+where, args...).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func workState(t *testing.T, l *liveTown, id string) map[string]any {
	t.Helper()
	var b []byte
	l.srv.Pool.QueryRow(context.Background(), `select state from town.work where id = $1`, id).Scan(&b)
	var st map[string]any
	json.Unmarshal(b, &st)
	return st
}

// TestWorkEngine: what a Work does besides plan, run and answer, on one core. A worker's question
// goes to the Mayor, who answers it or sends it on to the overseer. The overseer says something to a
// running and to a waiting Work, sends an answer back, and sends a finished Work again. pw stop holds
// the Works and kills their runs; pw start lets them go on; pw end ends one. The spend limits
// open the more | stop wait. Every control leaves a record.
func TestWorkEngine(t *testing.T) {
	l := startLiveTown(t)
	ctx, pool := context.Background(), l.srv.Pool
	if _, err := pool.Exec(ctx, `insert into knowledge.nodes (id, type, title, updated_by) values ('system/shop', 'system', 'shop', 'test')`); err != nil {
		t.Fatal(err)
	}
	asker := func(options []string) func(dbos.Context, flow.StepIn, *client.Client, *client.Client) flow.StepOut {
		return func(ctx dbos.Context, in flow.StepIn, tok, rc *client.Client) flow.StepOut {
			if strings.Contains(in.Prompt, "## Reply") {
				return finding("resumed: "+in.Prompt[strings.LastIndex(in.Prompt, "## Reply"):], 0.9)
			}
			if _, err := tok.Do(ctx, "POST", "/v1/runs/self/question", map[string]any{"text": "Which namespace runs it?",
				"notes": "nothing gathered yet", "options": options}, nil); err != nil {
				return flow.StepOut{Outcome: "failed", Reason: err.Error()}
			}
			// the token is dead once the run parked
			if _, err := tok.Do(ctx, "POST", "/v1/runs/self/question", map[string]any{"text": "again?", "notes": "n"}, nil); err == nil {
				return flow.StepOut{Outcome: "failed", Reason: "a second question was taken"}
			}
			return flow.StepOut{Outcome: "parked", Question: "Which namespace runs it?", Notes: "nothing gathered yet", Options: options}
		}
	}
	parkedJudge := func(reply bool) func(string, int) map[string]any {
		return func(p string, n int) map[string]any {
			switch {
			case n == 0 && !strings.Contains(p, "Worker A is parked and asks: Which namespace runs it?"):
				return map[string]any{"verdict": "ask", "question": "the judge prompt had no park", "why": "test"}
			case n == 0 && reply:
				return map[string]any{"verdict": "more", "why": "the Work says it", "replies": map[string]string{"A": "shop-eu, as the Work says"}}
			case n == 0:
				return map[string]any{"verdict": "ask", "for": "A", "why": "only the overseer knows where it runs"}
			}
			return nil
		}
	}
	release := make(chan struct{})
	scenes := map[string]*scene{
		"mayor-answers":    {work: asker(nil), judge: parkedJudge(true)},
		"overseer-answers": {work: asker([]string{"shop-eu", "shop-us"}), judge: parkedJudge(false)},
		"say": {work: func(ctx dbos.Context, in flow.StepIn, tok, rc *client.Client) flow.StepOut {
			if !strings.Contains(in.Run, ".A.1") {
				return finding("again looked", 0.9)
			}
			<-release
			return finding("the cache is warm", 0.9)
		}, judge: func(p string, n int) map[string]any {
			switch {
			case strings.Contains(p, "sent your answer back"):
				return answerTurn("the CDN is cold", "none")
			case n == 0:
				return answerTurn("Decide whether to flush the cache: it is warm.", "direction")
			}
			return nil
		}},
		"stop": {work: func(ctx dbos.Context, in flow.StepIn, tok, rc *client.Client) flow.StepOut {
			return untilCancelled(ctx, in.Run, rc)
		}},
		"workstop": {work: func(ctx dbos.Context, in flow.StepIn, tok, rc *client.Client) flow.StepOut {
			return untilCancelled(ctx, in.Run, rc)
		}},
		"held": {work: func(ctx dbos.Context, in flow.StepIn, tok, rc *client.Client) flow.StepOut {
			if strings.HasSuffix(in.Run, ".A.1") {
				return untilCancelled(ctx, in.Run, rc)
			}
			return finding("after the start", 0.9)
		}},
		"workspend": {work: func(ctx dbos.Context, in flow.StepIn, tok, rc *client.Client) flow.StepOut {
			rc.Do(ctx, "POST", "/v1/runs/"+in.Run+"/usage", map[string]any{"model": "m", "cost_usd": 0.25}, nil)
			return finding("dear", 0.9)
		}},
		"daymore": {}, "daystop": {},
	}
	fakeAgents(t, l, scenes)

	t.Run("a worker's question goes to the Mayor", func(t *testing.T) {
		mayor, _ := ask(t, l, "[s:mayor-answers] where does checkout run")
		over, _ := ask(t, l, "[s:overseer-answers] where does billing run")
		w := awaitWait(t, l, over, "A worker asks: Which namespace runs it?")
		if !strings.Contains(w.Question, "only the overseer knows") || !slices.Equal(w.Options, []string{"shop-eu", "shop-us"}) {
			t.Fatalf("the worker's question as the overseer reads it: %+v", w)
		}
		if err := reply(l, w.Item, "shop-us"); err != nil {
			t.Fatal(err)
		}
		for id, from := range map[string]string{mayor: "## Reply (from mayor", over: "## Reply (from overseer"} {
			if o := awaitWork(t, l, id); o.Outcome != "answered" {
				t.Fatalf("%s: %+v", id, o)
			}
			if n := records(t, l, `kind = 'unit' and name = 'ask' and work = $1`, id); n != map[bool]int{true: 0, false: 1}[id == mayor] {
				t.Fatalf("%s waited on the overseer %d times", id, n)
			}
			kids, _ := dbos.ListWorkflows(l.srv.Core.F.Ctx, dbos.WithFilterParentWorkflowID(id), dbos.WithFilterLoadInput(true))
			var cont string
			for _, k := range kids {
				if strings.HasSuffix(k.ID, ".A.1.c1") {
					cont = fmt.Sprint(k.Input)
				}
			}
			if !strings.Contains(cont, from) {
				t.Fatalf("%s: no continuation with the reply %q among %d runs: %.300s", id, from, len(kids), cont)
			}
		}
		_, judges, _ := scenes["overseer-answers"].seen()
		if len(judges) != 2 || strings.Contains(judges[1], "is parked") {
			t.Fatalf("judge turns after the reply: %d", len(judges))
		}
	})

	var said, saidShort string
	t.Run("say reaches a running and a waiting Work; again sends an answer back", func(t *testing.T) {
		said, saidShort = ask(t, l, "[s:say] is the cache warm")
		eventually(t, 30*time.Second, "step A runs", func() bool { _, _, runs := scenes["say"].seen(); return len(runs) == 1 })
		if err := post(ctx, l.session, "/v1/work/"+saidShort+"/say", map[string]string{"text": "look at the redis pods too"}, nil); err != nil {
			t.Fatal(err)
		}
		if st := workState(t, l, said); len(st["said"].([]any)) != 1 {
			t.Fatalf("said on the state: %v", st["said"])
		}
		close(release)
		w := awaitWait(t, l, said, "Decide whether to flush the cache")
		if !slices.Equal(w.Options, []string{"done", "again"}) {
			t.Fatalf("the answer's wait: %+v", w)
		}
		_, judges, _ := scenes["say"].seen()
		if !strings.Contains(judges[0], "The overseer said: look at the redis pods too") {
			t.Fatalf("the judge was not told:\n%s", judges[0])
		}
		if err := post(ctx, l.session, "/v1/work/"+saidShort+"/say", map[string]string{"text": "no hurry"}, nil); err != nil {
			t.Fatal(err)
		}
		eventually(t, 30*time.Second, "the waiting Work reads what was said", func() bool { return workState(t, l, said)["heard"] == float64(2) })
		if err := post(ctx, l.session, "/v1/work/"+saidShort+"/again", map[string]string{"text": "the cache is not it: look at the CDN"}, nil); err != nil {
			t.Fatal(err)
		}
		if o := awaitWork(t, l, said); o.Outcome != "answered" {
			t.Fatalf("after again: %+v", o)
		}
		_, judges, _ = scenes["say"].seen()
		last := judges[len(judges)-1]
		for _, want := range []string{"The overseer said: no hurry", "The overseer said: the cache is not it: look at the CDN", "sent your answer back"} {
			if !strings.Contains(last, want) {
				t.Fatalf("the judge after again has no %q:\n%s", want, last)
			}
		}
		if err := post(ctx, l.session, "/v1/work/"+saidShort+"/say", map[string]string{"text": "late"}, nil); status(t, err) != http.StatusNotFound {
			t.Fatalf("say to a finished Work: %v", err)
		}
	})

	t.Run("again on a finished Work starts the next one on its key", func(t *testing.T) {
		var out map[string]string
		if err := post(ctx, l.session, "/v1/work/"+saidShort+"/again", map[string]string{"text": "the CDN was fine: it is DNS"}, &out); err != nil {
			t.Fatal(err)
		}
		next := out["ref"]
		if cut := strings.LastIndex(said, "_"); next == said || !strings.HasPrefix(next, said[:cut+1]) { // the same key, a new number
			t.Fatalf("the next Work %s of %s", next, said)
		}
		if err := post(ctx, l.session, "/v1/work/"+saidShort+"/again", map[string]string{"text": "twice"}, nil); status(t, err) != http.StatusConflict {
			t.Fatalf("again while the next one works: %v", err)
		}
		if o := awaitWork(t, l, next); o.Outcome != "answered" {
			t.Fatalf("the next Work: %+v", o)
		}
		plans, _, _ := scenes["say"].seen()
		p := plans[len(plans)-1]
		for _, want := range []string{"work/" + saidShort, "the CDN is cold", "The overseer said: the CDN was fine: it is DNS"} {
			if !strings.Contains(p, want) {
				t.Fatalf("the next Work's plan prompt has no %q:\n%s", want, p)
			}
		}
	})

	t.Run("pw stop holds the Works and pw start lets them go on; pw end ends one", func(t *testing.T) {
		held, _ := ask(t, l, "[s:held] slow pods")
		eventually(t, 30*time.Second, "step A runs", func() bool { _, _, runs := scenes["held"].seen(); return len(runs) == 1 })
		if err := post(ctx, l.session, "/v1/stop", map[string]bool{"all": false}, nil); err != nil {
			t.Fatal(err)
		}
		eventually(t, 30*time.Second, "the Work holds", func() bool { return workState(t, l, held)["phase"] == flow.PhaseHeld })
		h, _ := dbos.RetrieveWorkflow[flow.StepOut](l.srv.Core.F.Ctx, held+".A.1")
		if st, err := h.GetStatus(); err != nil || st.Status != dbos.WorkflowStatusCancelled {
			t.Fatalf("the run while stopped: %v %v", st.Status, err)
		}
		time.Sleep(2 * time.Second)
		if _, _, runs := scenes["held"].seen(); len(runs) != 1 {
			t.Fatalf("a run started while stopped: %d", len(runs))
		}
		if err := post(ctx, l.session, "/v1/start", nil, nil); err != nil {
			t.Fatal(err)
		}
		if o := awaitWork(t, l, held); o.Outcome != "answered" {
			t.Fatalf("after start: %+v", o)
		}
		if _, _, runs := scenes["held"].seen(); len(runs) != 2 {
			t.Fatalf("runs of A: %d, want the cancelled one and one more", len(runs))
		}
		if n := records(t, l, `kind = 'control' and name in ('stop', 'start') and run = 'town' and labels->>'outcome' = 'done'`); n != 2 {
			t.Fatalf("control records of stop and start: %d", n)
		}

		stopped, short := ask(t, l, "[s:workstop] stuck job")
		eventually(t, 30*time.Second, "step A runs", func() bool { _, _, runs := scenes["workstop"].seen(); return len(runs) == 1 })
		if err := post(ctx, l.session, "/v1/work/"+short+"/stop", nil, nil); err != nil {
			t.Fatal(err)
		}
		hw, _ := dbos.RetrieveWorkflow[flow.WorkOut](l.srv.Core.F.Ctx, stopped)
		ha, _ := dbos.RetrieveWorkflow[flow.StepOut](l.srv.Core.F.Ctx, stopped+".A.1")
		for _, s := range []func() (dbos.WorkflowStatus, error){hw.GetStatus, ha.GetStatus} {
			eventually(t, 20*time.Second, "cancelled", func() bool { st, err := s(); return err == nil && st.Status == dbos.WorkflowStatusCancelled })
		}
		var rows, ended int
		pool.QueryRow(ctx, `select count(*) from town.work where id = $1`, stopped).Scan(&rows)
		pool.QueryRow(ctx, `select count(*) from knowledge.entries where node_id = $1 and text like 'ended stopped%'`, "work/"+short).Scan(&ended)
		if rows != 0 || ended != 1 || records(t, l, `kind = 'work' and work = $1 and labels->>'outcome' = 'stopped'`, stopped) != 1 {
			t.Fatalf("a stopped Work: row %d, its node's end %d", rows, ended)
		}
		if n := records(t, l, `kind = 'control' and name in ('say', 'again') and labels->>'outcome' = 'done'`); n != 4 {
			t.Fatalf("control records of say and again: %d", n)
		}
	})

	t.Run("a Work id never repeats, though upkeep deletes old records", func(t *testing.T) {
		first, _ := ask(t, l, "[s:daymore] the same question")
		awaitWork(t, l, first)
		second, _ := ask(t, l, "[s:daymore] the same question")
		awaitWork(t, l, second)
		sqlExec(t, l.srv, `delete from town.record where work = '`+first+`'`) // as upkeep does after limits.record_days
		third, short := ask(t, l, "[s:daymore] the same question")
		if third == first || third == second || !strings.HasSuffix(third, "_"+strings.TrimPrefix(short, "work-")) {
			t.Fatalf("ids %s, %s, then %s (%s)", first, second, third, short)
		}
		if o := awaitWork(t, l, third); o.Outcome != "answered" {
			t.Fatalf("the third Work: %+v", o)
		}
	})

	t.Run("spend limits open more | stop", func(t *testing.T) {
		lim := &l.srv.Town.Limits
		old := *lim
		t.Cleanup(func() { *lim = old })
		lim.WorkUSD = 0.2
		id, _ := ask(t, l, "[s:workspend] dear one")
		w := awaitWait(t, l, id, "reached limits.work_usd")
		if err := reply(l, w.Item, "stop"); err != nil {
			t.Fatal(err)
		}
		if o := awaitWork(t, l, id); o.Outcome != "unanswered" || o.Reason != "spend-limit" {
			t.Fatalf("per-Work limit: %+v", o)
		}
		var spent, recorded float64
		pool.QueryRow(ctx, `select `+flow.Spent(`work = $1`)+`, (select (measures->>'cost_usd')::float8 from town.record where kind = 'work' and work = $1)`, id).Scan(&spent, &recorded)
		if spent != 0.25 || recorded != 0.25 {
			t.Fatalf("spent %v, recorded on the Work %v", spent, recorded)
		}
		// a Work whose spend cannot be read is at its limit, never past it unchecked
		blind, blindShort := ask(t, l, "[s:daymore] spend unknown")
		sqlExec(t, l.srv, `insert into town.record (kind, at, name, work, measures) values ('cost', now() - interval '2 days', 'worker', '`+blind+`', '{"cost_usd": "x"}')`)
		awaitWait(t, l, blind, "reached limits.work_usd")
		sqlExec(t, l.srv, `delete from town.record where kind = 'cost' and work = '`+blind+`' and measures->>'cost_usd' = 'x'`)
		if err := post(ctx, l.session, "/v1/work/"+blindShort+"/stop", nil, nil); err != nil {
			t.Fatal(err)
		}
		*lim = old
		lim.TownDayUSD = 1
		sqlExec(t, l.srv, `insert into town.record (kind, name, measures) values ('cost', 'worker', '{"cost_usd": 5}')`)
		more, _ := ask(t, l, "[s:daymore] go on")
		stop, _ := ask(t, l, "[s:daystop] stop it")
		if err := reply(l, awaitWait(t, l, stop, "Today's spend reached").Item, "stop"); err != nil {
			t.Fatal(err)
		}
		if err := reply(l, awaitWait(t, l, more, "Today's spend reached").Item, "more"); err != nil {
			t.Fatal(err)
		}
		if o := awaitWork(t, l, stop); o.Outcome != "stopped" || o.Reason != flow.HaltSpend {
			t.Fatalf("day limit, stop: %+v", o)
		}
		if o := awaitWork(t, l, more); o.Outcome != "answered" {
			t.Fatalf("day limit, more: %+v", o)
		}
		if plans, _, runs := scenes["daystop"].seen(); len(plans)+len(runs) != 0 {
			t.Fatal("a run started past the day limit")
		}
	})
}
