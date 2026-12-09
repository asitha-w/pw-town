package flow

// Waiting for a person. A wait is kept in DBOS and nowhere else: the question is the workflow's
// event "wait" (its item id item-<n>, the question, the options, the message name wait-<n>), the
// workflow carries the attribute waiting while it waits, and it waits on that message name, which no
// other wait uses, so a late or repeated reply cannot answer the next question. The core's cache
// (waits.go) holds the open waits for the page and the reply path.
//
// A watch's news about a finding goes to its Work under the message name news. DBOS's Recv listens
// on one name at a time, so a Work waiting on wait-<n> would not hear it: the sender also sends a
// nudge (a Reply from news) under the open wait's name, read from the event, and the Work reads
// the news itself. The Work reads its news once more right after it opens a wait, so news sent
// before the event was set is read too.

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
	Question string
	Options  []string // empty: any text
	Timeout  time.Duration
	// News, when set, is called when news may have come; true ends the wait (the thing waited about
	// is gone).
	News func() (bool, error)
}

// Who sent a Reply.
const (
	FromOverseer = "overseer"
	FromNews     = "news"
)

// Reply is what wakes a wait: the overseer's words, or a nudge that news came.
type Reply struct {
	From string `json:"from"`
	Text string `json:"text,omitempty"`
}

// The states a watch's news says a finding is in.
const (
	NewsStill = "still" // the watch printed it again
	NewsGone  = "gone"  // the watch no longer prints it
)

// News is what a watch's run says about a Work's finding.
type News struct {
	State   string `json:"state"`
	Summary string `json:"summary,omitempty"`
	Run     string `json:"run"` // the watch run that saw it
}

// Messages: an agent run's outcome (its workflow reads it), a Work's news, and the event a wait is.
const (
	MsgOutcome = "outcome"
	MsgNews    = "news"
	EventWait  = "wait"
)

// WaitForPerson is the only place a workflow waits for a person. It opens the wait (its item id
// issued, the cache told, the event and the attribute set), waits on the wait's message name until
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
		w := client.Wait{Item: item, Work: wf, Question: runes.Cut(a.Question, 4000, ""), Options: a.Options,
			Message: "wait-" + strings.TrimPrefix(item, "item-"), Since: now, Until: now.Add(a.Timeout)}
		c.Waits.add(w)
		return w, nil
	}, dbos.WithStepName("wait-open"))
	if err != nil {
		return Reply{}, false, err
	}
	if err := dbos.SetEvent(ctx, EventWait, w); err != nil {
		return Reply{}, false, err
	}
	if err := dbos.SetWorkflowAttributes(ctx, wf, map[string]any{"waiting": true}, dbos.WithMergeAttributes()); err != nil {
		return Reply{}, false, err
	}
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
		r, err = dbos.Recv[Reply](ctx, w.Message, max(left, time.Millisecond))
		switch {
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
	if err := dbos.SetEvent(ctx, EventWait, client.Wait{}); err != nil {
		return Reply{}, false, err
	}
	err = dbos.SetWorkflowAttributes(ctx, wf, map[string]any{"waiting": false}, dbos.WithMergeAttributes())
	r.Text = strings.TrimSpace(r.Text)
	return r, timedOut, err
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

// SendNews tells a Work what its watch's run saw of its finding (from inside the watch's
// workflow): the news under its own name, and a nudge under the name of the wait the Work has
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
