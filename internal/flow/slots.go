package flow

import (
	"context"
	"sync"
)

// startSlots is how many investigations run their start reads at once: a quarter of the core's
// pool, at least one. The pool is shared with DBOS (one connection it keeps for LISTEN, its
// queue polling) and the HTTP API, which keep the rest.
func startSlots(maxConns int32) int { return max(1, int(maxConns)/4) }

// slots is the semaphore behind Core.startSlot, sized from the pool on first use.
type slots struct {
	once sync.Once
	ch   chan struct{}
}

// startSlot waits for a start slot and returns its release, which is safe to call more than once.
// It is in-process only: a replay takes a slot as the first run did, and nothing about it is
// recorded, so the workflow's steps are the same either way.
func (c *Core) startSlot(ctx context.Context) (func(), error) {
	c.starts.once.Do(func() {
		n := 1
		if c.Pool != nil {
			n = startSlots(c.Pool.Config().MaxConns)
		}
		c.starts.ch = make(chan struct{}, n)
	})
	select {
	case c.starts.ch <- struct{}{}:
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	var once sync.Once
	return func() { once.Do(func() { <-c.starts.ch }) }, nil
}
