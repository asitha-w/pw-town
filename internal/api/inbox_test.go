package api

import (
	"context"
	"net/http"
	"testing"
	"time"

	"github.com/dbos-inc/dbos-transact-golang/dbos"

	"github.com/asitha-w/pw-town/internal/api/client"
	"github.com/asitha-w/pw-town/internal/flow"
	"github.com/asitha-w/pw-town/internal/inbox"
)

type waitIn struct {
	Thread, Key string
	TimeoutS    int
}

type waitOut struct {
	Reply    string
	TimedOut bool
}

var testCore *flow.Core

// waitTest asks one question on a Thread, as an investigation will (registered only in tests).
func waitTest(ctx dbos.Context, in waitIn) (waitOut, error) {
	r, to, err := flow.WaitForPerson[string](ctx, testCore, inbox.Item{WaitKey: in.Key, Thread: in.Thread, Kind: inbox.Direction, What: "question",
		Addressee: "session", Subject: "inv:ik-test", Body: "which namespace?", Author: "mayor", Command: `pw reply {id} "<text>"`,
		Message: flow.MsgReply + in.Key}, time.Duration(in.TimeoutS)*time.Second)
	return waitOut{r, to}, err
}

func registerTest(d dbos.Context, core *flow.Core) {
	testCore = core
	dbos.RegisterWorkflow(d, waitTest, dbos.WithWorkflowName("waitTest"))
}

func threadWork(t *testing.T, s *Server, id string) string {
	var st string
	s.Pool.QueryRow(context.Background(), `select work from town.threads where id = $1`, id).Scan(&st)
	return st
}

func TestInbox(t *testing.T) {
	l := startLiveTown(t)
	ctx, s := context.Background(), l.srv
	tp := "th-wait01"
	if _, err := s.Pool.Exec(ctx, `insert into town.threads (id, key, title, source, work) values ($1, 'k/wait', 'wait', 'overseer', 'investigating')`, tp); err != nil {
		t.Fatal(err)
	}

	// Open twice under one wait key: one row, one id
	it := inbox.Item{WaitKey: "x:power", Thread: "th-health", Kind: "approval", Addressee: "session", Subject: "config:1", Author: "core", Body: "b"}
	a, err1 := inbox.Open(ctx, inbox.Pgx(s.Pool), it)
	b, err2 := inbox.Open(ctx, inbox.Pgx(s.Pool), it)
	if err1 != nil || err2 != nil || a != b || a != "approve-power-1" {
		t.Fatalf("open twice: %s %s %v %v", a, b, err1, err2)
	}
	it.WaitKey = "x:power:again" // the same name taken: the next free one
	if c, err := inbox.Open(ctx, inbox.Pgx(s.Pool), it); err != nil || c != "approve-power-1-2" {
		t.Fatalf("a second row about the same thing: %s %v", c, err)
	}

	// a long poll returns within 2 s of a new row
	got := make(chan []inbox.Row, 1)
	go func() {
		var rows []inbox.Row
		l.session.Do(ctx, http.MethodGet, "/v1/inbox?wait=20", nil, &rows) // since: the core's now
		got <- rows
	}()
	time.Sleep(500 * time.Millisecond)
	h, err := dbos.RunWorkflow(s.Core.F.Ctx, waitTest, waitIn{tp, "wf-q1:question", 60}, dbos.WithWorkflowID("wf-q1"))
	if err != nil {
		t.Fatal(err)
	}
	start := time.Now()
	var rows []inbox.Row
	select {
	case rows = <-got:
	case <-time.After(5 * time.Second):
		t.Fatal("long poll did not return")
	}
	if time.Since(start) > 2*time.Second || len(rows) != 1 || rows[0].Title != "Direction: investigation ik-test asks you a question" {
		t.Fatalf("long poll: %+v after %s", rows, time.Since(start))
	}
	q := rows[0]
	if st := threadWork(t, s, tp); st != "waiting" {
		t.Fatalf("thread %s while waiting", st)
	}

	// reply: the workflow gets it once; a second reply is 409
	if _, err := l.session.Do(ctx, http.MethodPost, "/v1/inbox/"+q.ID+"/reply", map[string]string{"text": "shop"}, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := l.session.Do(ctx, http.MethodPost, "/v1/inbox/"+q.ID+"/reply", map[string]string{"text": "again"}, nil); err == nil || err.(*client.Error).Status != 409 {
		t.Fatalf("second reply: %v", err)
	}
	out, err := h.GetResult(dbos.WithHandleTimeout(10 * time.Second))
	if err != nil || out.Reply != "shop" || out.TimedOut {
		t.Fatalf("waitTest: %+v %v", out, err)
	}
	if st := threadWork(t, s, tp); st != "investigating" {
		t.Fatalf("thread %s after the reply", st)
	}

	// a timeout expires the row and says so
	h2, _ := dbos.RunWorkflow(s.Core.F.Ctx, waitTest, waitIn{tp, "wf-q2:question", 1}, dbos.WithWorkflowID("wf-q2"))
	out, err = h2.GetResult(dbos.WithHandleTimeout(15 * time.Second))
	var st string
	s.Pool.QueryRow(ctx, `select state from town.inbox where wait_key = 'wf-q2:question'`).Scan(&st)
	if err != nil || !out.TimedOut || st != "expired" {
		t.Fatalf("timeout: %+v %v row %s", out, err, st)
	}

	// W6: a reply that lands between the timeout and the expiry is the reply
	s.Core.Hook = func(p string) {
		if p == "wait-timed-out:wf-q3:question" {
			var id string
			s.Pool.QueryRow(ctx, `select id from town.inbox where wait_key = 'wf-q3:question'`).Scan(&id)
			replyRow(t, l, id, "late")
		}
	}
	h3, _ := dbos.RunWorkflow(s.Core.F.Ctx, waitTest, waitIn{tp, "wf-q3:question", 1}, dbos.WithWorkflowID("wf-q3"))
	out, err = h3.GetResult(dbos.WithHandleTimeout(15 * time.Second))
	s.Core.Hook = nil
	s.Pool.QueryRow(ctx, `select state from town.inbox where wait_key = 'wf-q3:question'`).Scan(&st)
	if err != nil || out.TimedOut || out.Reply != "late" || st != "replied" {
		t.Fatalf("late reply: %+v %v row %s", out, err, st)
	}

	// Town Health: say, and seeing it as a whole is refused
	if _, err := l.session.Do(ctx, http.MethodPost, "/v1/threads/th-health/say", map[string]string{"text": "hello"}, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := l.session.Do(ctx, http.MethodPost, "/v1/threads/th-health/seen", nil, nil); err == nil {
		t.Fatal("Town Health seen")
	}
	var log []logEntry
	l.session.Do(ctx, http.MethodGet, "/v1/threads/th-health/log", nil, &log)
	if len(log) < 2 || log[len(log)-1].Kind != "inbox" && log[len(log)-1].Text != "hello" {
		t.Fatalf("log %+v", log)
	}
}
