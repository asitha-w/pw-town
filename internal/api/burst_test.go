package api

import (
	"context"
	"fmt"
	"sync"
	"testing"
	"time"
)

// TestInvestigationBurst: 50 investigations started at once on a core whose pool has 4
// connections all finish, and the API answers while they run. An investigation that held a
// transaction while it waited for a second connection would take the whole pool and stop both.
func TestInvestigationBurst(t *testing.T) {
	const n = 50
	l := startLiveTownPool(t, 4)
	fs := startFakeSteps(t, l, quickInvestigation)
	for i := range 7 {
		startFakeStepsAs(t, l, fmt.Sprintf("fake-steps-%d", i), quickInvestigation)
	}
	side := fs.pool(t, l) // counts on a pool of its own: the core's may be the one that is stuck
	ctx := context.Background()
	for i := range n {
		id := fmt.Sprintf("th-burst%02d", i)
		if _, err := side.Exec(ctx, `insert into town.threads (id, key, title, source) values ($1, $2, 'why is shop slow', 'overseer')`,
			id, "burst/"+id); err != nil {
			t.Fatal(err)
		}
	}
	// all at once, as a watch run's findings revive their Threads together
	var wg sync.WaitGroup
	errs := make(chan error, n)
	for i := range n {
		wg.Add(1)
		go func() {
			defer wg.Done()
			cctx, cancel := context.WithTimeout(ctx, 30*time.Second)
			defer cancel()
			errs <- post(cctx, l.session, fmt.Sprintf("/v1/threads/th-burst%02d/reinvestigate", i), map[string]string{}, nil)
		}()
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatalf("start: %v", err)
		}
	}
	answered := func() int {
		var k int
		cctx, cancel := context.WithTimeout(ctx, 10*time.Second)
		defer cancel()
		side.QueryRow(cctx, `select count(*) from town.investigations where thread_id like 'th-burst%' and outcome = 'answered'`).Scan(&k)
		return k
	}
	slowest := time.Duration(0)
	for deadline := time.Now().Add(120 * time.Second); answered() < n; time.Sleep(200 * time.Millisecond) {
		cctx, cancel := context.WithTimeout(ctx, 10*time.Second)
		t0 := time.Now()
		_, err := l.session.Do(cctx, "GET", "/v1/inbox", nil, nil)
		cancel()
		if err != nil {
			t.Fatalf("the API stopped answering during the burst (%d of %d answered): %v", answered(), n, err)
		}
		slowest = max(slowest, time.Since(t0))
		if time.Now().After(deadline) {
			t.Fatalf("%d of %d investigations answered after 120 s", answered(), n)
		}
	}
	t.Logf("%d investigations answered; slowest API call during the burst %v", n, slowest)
}
