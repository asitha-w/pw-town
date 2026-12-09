package api

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/dbos-inc/dbos-transact-golang/dbos"

	"github.com/asitha-w/pw-town/internal/api/client"
	"github.com/asitha-w/pw-town/internal/flow"
	"github.com/asitha-w/pw-town/internal/town"
)

func registerTest(dbos.Context, *flow.Core) {}

func post(ctx context.Context, c *client.Client, path string, in, out any) error {
	_, err := c.Do(ctx, "POST", path, in, out)
	return err
}

func result(v any) flow.StepOut {
	b, _ := json.Marshal(v)
	return flow.StepOut{Outcome: "result", Result: b}
}

func finding(text string, conf float64) flow.StepOut {
	return result(map[string]any{"finding": text, "evidence": []map[string]string{{"node": "system/shop", "note": "n"}}, "confidence": conf})
}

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

// hallServer is a server over a fresh database and a town with a runner that is never seen, an
// connection the signed manifest does not hold (power-pending), and a $1 daily limit.
func hallServer(t *testing.T) (*Server, *client.Client) {
	t.Helper()
	dir, _ := testTown(t)
	pool := dbPool(t)
	s, ts := testServer(t, pool, routes)
	c, err := town.Load(dir)
	if err != nil {
		t.Fatal(err)
	}
	c.Runners[0].ExecutorIDs = []string{"runner-w1"}
	c.Connections = map[string]town.Connection{"kube": {Tool: "kubectl", Context: "kind-x"}}
	c.Limits.TownDayUSD = 1
	s.Town, s.Dir = c, dir
	return s, client.New(ts.URL, callerTokens[Session])
}

func sqlExec(t *testing.T, s *Server, sql ...string) {
	t.Helper()
	for _, q := range sql {
		if _, err := s.Pool.Exec(context.Background(), q); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
}
