package flow

// The core's cache of open waits: what the page's inbox, its counts and pw inbox read, so a click or
// a count costs no query. WaitForPerson writes it once DBOS holds a wait (its event and attribute),
// on every execution, a replay too; the reply path takes the item out the moment it accepts a reply,
// before the workflow wakes, so a second reply is refused at once. It holds nothing DBOS does not:
// CheckWaits rebuilds it from DBOS (the pending workflows with the attribute waiting, and each one's
// event), at start and on a timer, and keeps what it found different as a problem the Doctor shows.

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/dbos-inc/dbos-transact-golang/dbos"

	"github.com/asitha-w/pw-town/internal/api/client"
)

// Errors of Reply.
var (
	ErrNoWait    = errors.New("no open wait with that item: it was answered, withdrawn or never opened")
	ErrNotOption = errors.New("not one of the wait's options")
)

// Waits is the cache. Changed, when set, is told after every change (the page's notice).
type Waits struct {
	mu      sync.Mutex
	open    map[string]client.Wait
	touched map[string]time.Time // items opened or taken lately: a check does not count them as different
	diff    []string             // what the last check found different
	Changed func()
}

func (ws *Waits) change(f func()) {
	ws.mu.Lock()
	if ws.open == nil {
		ws.open, ws.touched = map[string]client.Wait{}, map[string]time.Time{}
	}
	f()
	ws.mu.Unlock()
	if ws.Changed != nil {
		ws.Changed()
	}
}

func (ws *Waits) add(w client.Wait) {
	ws.change(func() { ws.open[w.Item], ws.touched[w.Item] = w, time.Now() })
}

// take removes an item and returns it; false when it is not open.
func (ws *Waits) take(item string) (w client.Wait, ok bool) {
	ws.change(func() {
		if w, ok = ws.open[item]; ok {
			delete(ws.open, item)
			ws.touched[item] = time.Now()
		}
	})
	return w, ok
}

// drop removes every wait of a workflow (one that was stopped).
func (ws *Waits) drop(wf string) {
	ws.change(func() {
		for k, w := range ws.open {
			if w.Work == wf {
				delete(ws.open, k)
			}
		}
	})
}

// Forget empties the cache: the next check fills it from DBOS.
func (ws *Waits) Forget() { ws.change(func() { clear(ws.open); clear(ws.touched) }) }

// List is the open waits, oldest first.
func (ws *Waits) List() []client.Wait {
	ws.mu.Lock()
	defer ws.mu.Unlock()
	out := []client.Wait{}
	for _, w := range ws.open {
		out = append(out, w)
	}
	slices.SortFunc(out, func(a, b client.Wait) int { return a.Since.Compare(b.Since) })
	return out
}

// Of is the open waits of one workflow.
func (ws *Waits) Of(wf string) []client.Wait {
	return slices.DeleteFunc(ws.List(), func(w client.Wait) bool { return w.Work != wf })
}

// Different is what the last check found different between the cache and DBOS; nil when they agreed.
func (ws *Waits) Different() []string {
	ws.mu.Lock()
	defer ws.mu.Unlock()
	return slices.Clone(ws.diff)
}

// waitSettle is how long an item opened or taken is left out of a check: DBOS's attribute and the
// cache change in separate steps, so for a moment they differ by design.
const waitSettle = 30 * time.Second

// CheckWaits reads the open waits from DBOS alone and makes the cache hold them; it returns, and
// keeps for the Doctor, what was different (an item DBOS has and the cache had not, or the other
// way), leaving out items opened or taken in the last waitSettle. At start the cache is empty and
// what it finds is not a problem: RebuildWaits.
func (c *Core) CheckWaits(ctx context.Context) ([]string, error) {
	truth, err := c.dbosWaits()
	if err != nil {
		return nil, err
	}
	var diff []string
	c.Waits.change(func() {
		recent := func(item string) bool { return time.Since(c.Waits.touched[item]) < waitSettle }
		for item := range truth {
			if _, ok := c.Waits.open[item]; !ok && !recent(item) {
				diff = append(diff, item+" is open in DBOS but was not in the cache")
			}
		}
		next := map[string]client.Wait{}
		for item, w := range c.Waits.open {
			if _, ok := truth[item]; !ok && !recent(item) {
				diff = append(diff, item+" was in the cache but is not open in DBOS")
			} else if !ok {
				next[item] = w // opened a moment ago: DBOS has it in a step or two
			}
		}
		for item, w := range truth {
			if _, open := c.Waits.open[item]; open || !recent(item) {
				next[item] = w // not one replied to a moment ago, which DBOS still holds until it wakes
			}
		}
		for item, t := range c.Waits.touched {
			if time.Since(t) > time.Hour {
				delete(c.Waits.touched, item)
			}
		}
		c.Waits.open = next
		slices.Sort(diff)
		c.Waits.diff = diff
	})
	return diff, nil
}

// RebuildWaits fills the cache from DBOS at the core's start; the cache was empty, so nothing it
// finds is a problem.
func (c *Core) RebuildWaits(ctx context.Context) error {
	_, err := c.CheckWaits(ctx)
	c.Waits.change(func() { c.Waits.diff = nil })
	return err
}

// dbosWaits is every open wait as DBOS holds it: the unfinished workflows with the attribute
// waiting, and each one's event. Enqueued counts: a core that starts again puts the workflows it
// recovers back on their queue, and a Work waiting when the core went down is enqueued until it is
// taken again, still waiting.
func (c *Core) dbosWaits() (map[string]client.Wait, error) {
	ws, err := dbos.ListWorkflows(c.F.Ctx, dbos.WithFilterStatus(dbos.WorkflowStatusPending, dbos.WorkflowStatusEnqueued),
		dbos.WithFilterAttributes(map[string]any{"waiting": true}),
		dbos.WithFilterLoadInput(false), dbos.WithFilterLoadOutput(false))
	if err != nil {
		return nil, err
	}
	out := map[string]client.Wait{}
	for _, s := range ws {
		w, err := dbos.GetEvent[client.Wait](c.F.Ctx, s.ID, EventWait, time.Millisecond)
		if err != nil && !errors.Is(err, dbos.ErrTimeout) {
			return nil, err
		}
		if w.Item != "" {
			out[w.Item] = w
		}
	}
	return out, nil
}

// Reply answers an open wait: the item comes out of the cache (a second reply finds it gone), then
// the reply goes to its workflow under the wait's own message name. A reply that is not one of
// the wait's options is refused and the item stays.
func (c *Core) Reply(item, text string) (client.Wait, error) {
	w, ok := c.Waits.take(strings.ToLower(strings.TrimSpace(item)))
	if !ok {
		return w, ErrNoWait
	}
	text = strings.TrimSpace(text)
	if len(w.Options) > 0 && !slices.Contains(w.Options, strings.ToLower(text)) {
		c.Waits.add(w)
		return w, fmt.Errorf("%w: reply %s", ErrNotOption, strings.Join(w.Options, ", "))
	}
	if len(w.Options) > 0 {
		text = strings.ToLower(text)
	}
	if err := dbos.Send(c.F.Ctx, w.Work, Reply{From: FromOverseer, Text: text, Item: w.Item}, w.Message, dbos.WithIdempotencyKey(w.Item)); err != nil {
		c.Waits.add(w)
		return w, err
	}
	return w, nil
}
