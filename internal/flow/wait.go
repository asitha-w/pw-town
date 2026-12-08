package flow

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/dbos-inc/dbos-transact-golang/dbos"

	"github.com/asitha-w/pw-town/internal/inbox"
)

// WaitForPerson is the only place a core workflow waits for a person. It opens the
// inbox row (a no-op when the API already opened it under the same wait key) and sets its Thread
// to waiting in one transaction, waits for the reply on item.Message, and on timeout expires the
// row. Either way the Thread goes back to investigating.
func WaitForPerson[R any](ctx dbos.Context, c *Core, item inbox.Item, timeout time.Duration) (reply R, timedOut bool, err error) {
	ds := c.F.DS
	wfID, err := dbos.GetWorkflowID(ctx)
	if err != nil {
		return reply, false, err
	}
	item.WfID = wfID
	if item.Expires.IsZero() {
		at, err := dbos.RunAsStep(ctx, func(context.Context) (time.Time, error) { return time.Now().Add(timeout), nil }, dbos.WithStepName("wait-expires"))
		if err != nil {
			return reply, false, err
		}
		item.Expires = at
	}
	if _, err = dbos.RunAsTransaction(ctx, ds, func(tctx context.Context, tx dbos.Tx) (string, error) {
		id, err := inbox.Open(tctx, tx, item)
		if err == nil {
			err = inbox.SetThreadWork(tctx, tx, item.Thread, "waiting")
		}
		return id, err
	}, dbos.WithStepName("wait-open")); err != nil {
		return reply, false, err
	}
	reply, err = dbos.Recv[R](ctx, item.Message, timeout)
	if errors.Is(err, dbos.ErrTimeout) {
		timedOut, err = true, nil
		if c.Hook != nil {
			c.Hook("wait-timed-out:" + item.WaitKey)
		}
	}
	if err != nil {
		return reply, false, err
	}
	// A reply that lands between the timeout and the expiry has closed the row (and sent its
	// message): it is the reply, not a timeout.
	late, err := dbos.RunAsTransaction(ctx, ds, func(tctx context.Context, tx dbos.Tx) (*string, error) {
		var late *string
		if timedOut {
			if err := inbox.Expire(tctx, tx, item.WaitKey); err != nil {
				return nil, err
			}
			tx.QueryRow(tctx, `select reply from town.inbox where wait_key = $1 and state = 'replied'`, item.WaitKey).Scan(&late)
		}
		return late, inbox.SetThreadWork(tctx, tx, item.Thread, "investigating")
	}, dbos.WithStepName("wait-close"))
	if err != nil || late == nil {
		return reply, timedOut, err
	}
	// take the message too, so a later wait on the same message never reads it as its own
	reply, err = dbos.Recv[R](ctx, item.Message, 10*time.Second)
	if errors.Is(err, dbos.ErrTimeout) { // the reply is a string, as inbox.Close sends it
		b, _ := json.Marshal(*late)
		err = json.Unmarshal(b, &reply)
	}
	return reply, false, err
}
