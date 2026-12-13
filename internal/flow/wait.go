package flow

// Waiting for a person. A wait is kept in DBOS and nowhere else: the question is the workflow's
// event "wait" (its item id item-<n>, the question, the options, the message name wait-<n>), the
// workflow carries the attribute waiting while it waits, and it waits on that message name, which no
// other wait uses, so a late or repeated reply cannot answer the next question. The core's cache
// (waits.go) holds the open waits for the page and the reply path.
//
// News for a Work goes to it under the message name news: what its watch saw of its finding, and
// what the overseer said to it (pw say). DBOS's Recv listens on one name at a time, so a Work
// waiting on wait-<n> would not hear it: the sender also sends a nudge (a Reply from news) under the
// open wait's name, read from the event, and the Work reads the news itself. The Work reads its
// news once more right after it opens a wait, so news sent before the event was set is read too.
//
// A Work the kill switch holds (pw stop) waits on the message name town, which pw start sends to
// every live Work: that wait is on the town's switch, not on a person's answer, and opens nothing.

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/dbos-inc/dbos-transact-golang/dbos"

	"github.com/asitha-w/pw-town/internal/api/client"
	"github.com/asitha-w/pw-town/internal/runes"
)

// Ask is one question for the overseer.
type Ask struct {
	Kind     string // what kind of question, as the unit ask labels it; on the wait for the page
	Question string
	Options  []string // empty: any text
	Timeout  time.Duration
	// News, when set, is called when news may have come; true ends the wait (the thing waited about
	// is gone).
	News func() (bool, error)
	// Check, when set, is called every Every while the wait is open (a durable timer, no model);
	// true ends the wait as News does (the thing waited about happened: a pull request merged).
	Check func() (bool, error)
	Every time.Duration
}

// Who sent a Reply.
const (
	FromOverseer = "overseer"
	FromNews     = "news"
)

// Reply is what wakes a wait: the overseer's words (and the item they answered), or a nudge
// that news came.
type Reply struct {
	From string `json:"from"`
	Text string `json:"text,omitempty"`
	Item string `json:"item,omitempty"`
}

// What news says: the states a watch's run says a finding is in, and the overseer's words.
const (
	NewsStill = "still" // the watch printed it again
	NewsGone  = "gone"  // the watch no longer prints it
	NewsSaid  = "said"  // the overseer said something to the Work (pw say): Summary is the words
)

// News is what a watch's run says about a Work's finding, or what the overseer said to the Work.
type News struct {
	State   string `json:"state"`
	Summary string `json:"summary,omitempty"`
	Run     string `json:"run,omitempty"` // the watch run that saw it
}

// Messages: an agent run's outcome (its workflow reads it), a Work's news, the word pw start sends,
// and the event a wait is.
const (
	MsgOutcome = "outcome"
	MsgNews    = "news"
	MsgTown    = "town"
	EventWait  = "wait"
)

// WaitForPerson is the only place a workflow waits for a person. It opens the wait (its item id
// issued, the event and the attribute set, then the cache told), waits on the wait's message name until
// the overseer replies, the timeout passes or a.News says to stop, then closes it.
func WaitForPerson(ctx dbos.Context, c *Core, a Ask) (Reply, bool, error) {
	wf, err := dbos.GetWorkflowID(ctx)
	if err != nil {
		return Reply{}, false, err
	}
	w, err := dbos.RunAsStep(ctx, func(sctx context.Context) (client.Wait, error) {
		var item string
		if err := c.Pool.QueryRow(sctx, `select town.issue('item', $1)`, wf).Scan(&item); err != nil {
			return client.Wait{}, err
		}
		now := time.Now().UTC()
		w := client.Wait{Item: item, Work: wf, Kind: a.Kind, Question: runes.Cut(a.Question, 4000, ""), Options: a.Options,
			Message: "wait-" + strings.TrimPrefix(item, "item-"), Since: now, Until: now.Add(a.Timeout)}
		return w, nil
	}, dbos.WithStepName("wait-open"))
	if err != nil {
		return Reply{}, false, err
	}
	if c.Hook != nil {
		c.Hook("wait-opened")
	}
	if err := dbos.SetEvent(ctx, EventWait, w); err != nil {
		return Reply{}, false, err
	}
	if err := dbos.SetWorkflowAttributes(ctx, wf, map[string]any{"waiting": true}, dbos.WithMergeAttributes()); err != nil {
		return Reply{}, false, err
	}
	// the cache only once DBOS holds the wait, and on every execution: a core that stopped between
	// the item and the attribute replays to here, so its wait is in the inbox at once
	c.Waits.add(w)
	var r Reply
	timedOut, stop := false, false
	if a.News != nil {
		stop, err = a.News()
	}
	for n := 0; !stop && !timedOut && err == nil && r.From != FromOverseer; n++ {
		var left time.Duration
		if left, err = dbos.RunAsStep(ctx, func(context.Context) (time.Duration, error) { return time.Until(w.Until), nil },
			dbos.WithStepName(fmt.Sprintf("wait-left:%d", n))); err != nil {
			break
		}
		slice := left
		if a.Check != nil && a.Every < left {
			slice = a.Every
		}
		r, err = dbos.Recv[Reply](ctx, w.Message, max(slice, time.Millisecond))
		switch {
		case errors.Is(err, dbos.ErrTimeout) && slice < left:
			stop, err = a.Check()
		case errors.Is(err, dbos.ErrTimeout):
			timedOut, err = true, nil
		case err == nil && r.From == FromNews && a.News != nil:
			stop, err = a.News()
		}
	}
	if err != nil {
		return Reply{}, false, err
	}
	if stop {
		r = Reply{From: FromNews}
	}
	if _, err := dbos.RunAsStep(ctx, func(context.Context) (bool, error) {
		c.Waits.take(w.Item)
		return true, nil
	}, dbos.WithStepName("wait-close")); err != nil {
		return Reply{}, false, err
	}
	c.Waits.take(w.Item) // a replay of a wait closed long ago adds it above: out again
	if err := dbos.SetEvent(ctx, EventWait, client.Wait{}); err != nil {
		return Reply{}, false, err
	}
	err = dbos.SetWorkflowAttributes(ctx, wf, map[string]any{"waiting": false}, dbos.WithMergeAttributes())
	r.Text = strings.TrimSpace(r.Text)
	return r, timedOut, err
}

// recvNews waits up to d for one news message, as a following Work waits for its finding to go;
// false when none came.
func recvNews(ctx dbos.Context, d time.Duration) (News, bool, error) {
	n, err := dbos.Recv[News](ctx, MsgNews, d)
	if errors.Is(err, dbos.ErrTimeout) {
		return n, false, nil
	}
	return n, err == nil, err
}

// readNews takes every news message waiting for the workflow, oldest first.
func readNews(ctx dbos.Context) ([]News, error) {
	var out []News
	for {
		m, err := dbos.Recv[News](ctx, MsgNews, time.Millisecond)
		if errors.Is(err, dbos.ErrTimeout) {
			return out, nil
		}
		if err != nil {
			return out, err
		}
		out = append(out, m)
	}
}

// awaitStart holds a workflow while the town is stopped: it returns when pw start sends the word,
// or after an hour, and the caller checks the switch again.
func awaitStart(ctx dbos.Context) error {
	_, err := dbos.Recv[bool](ctx, MsgTown, time.Hour)
	if errors.Is(err, dbos.ErrTimeout) {
		return nil
	}
	return err
}

// SendNews tells a Work what its watch's run saw of its finding (from inside the watch's
// workflow), or what the overseer said to it (from the core): the news under its own name, and a nudge under the name of the wait the Work has
// open, if it has one, so a waiting Work reads it.
func SendNews(ctx dbos.Context, work string, n News) error {
	if err := dbos.Send(ctx, work, n, MsgNews); err != nil {
		return err
	}
	w, err := dbos.GetEvent[client.Wait](ctx, work, EventWait, time.Millisecond)
	if err != nil && !errors.Is(err, dbos.ErrTimeout) {
		return err
	}
	if w.Message == "" {
		return nil
	}
	return dbos.Send(ctx, work, Reply{From: FromNews}, w.Message)
}
