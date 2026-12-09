package api

import (
	"context"
	"testing"
	"time"

	"github.com/asitha-w/pw-town/internal/api/client"
)

// B6: a step's expiry counts from its claim, so a step that waited over two hours for a runner
// is still claimed, and gets its two hours from then.
func TestStepClaimAfterLongWait(t *testing.T) {
	pool := dbPool(t)
	_, ts := testServer(t, pool, routes)
	ctx := context.Background()
	if _, err := pool.Exec(ctx, `insert into town.tasks (id, kind, queue, token_hash, started_at, expires_at)
		values ('ikw0001.A.1', 'step', 'agents', '', now() - interval '3 hours', now() - interval '1 hour')`); err != nil {
		t.Fatal(err)
	}
	var claim map[string]string
	if err := post(ctx, client.New(ts.URL, callerTokens[Runner]), "/v1/tasks/ikw0001.A.1/claim", nil, &claim); err != nil {
		t.Fatal(err)
	}
	var left time.Duration
	pool.QueryRow(ctx, `select expires_at - now() from town.tasks where id = 'ikw0001.A.1'`).Scan(&left)
	if left < 119*time.Minute || left > 121*time.Minute {
		t.Errorf("expires in %s after the claim, want 2h", left)
	}
}
