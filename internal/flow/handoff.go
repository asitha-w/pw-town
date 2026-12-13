package flow

// The core serves the calls queue itself: its command workflow hands each brokered command to the
// runner that holds the connection, which claims it over the API, and waits durably for its outcome
// (docs/design/rings.md). No runner opens the database to carry a call.

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/dbos-inc/dbos-transact-golang/dbos"
)

// MsgCarried wakes a command workflow: its hand-off has an outcome, or was made lost.
const MsgCarried = "carried"

// Handoff is what a runner gets when it claims a call: the command and the connection it runs as.
type Handoff struct {
	CommandIn
	Tool    string `json:"tool"`
	Context string `json:"context,omitempty"`
}

// command is the core's stand-in for the runner that holds the connection: step hand writes the
// hand-off, the workflow waits until it is carried or due, and step settle takes its outcome, or
// makes it lost in the same statement so that no late outcome lands after.
func (c *Core) command(ctx dbos.Context, in CommandIn) (CallOut, error) {
	wait, err := dbos.RunAsStep(ctx, func(sctx context.Context) (time.Duration, error) { return c.hand(sctx, in) }, dbos.WithStepName("hand"))
	if err != nil {
		return CallOut{}, err
	}
	if _, err := dbos.Recv[string](ctx, MsgCarried, wait); err != nil && !errors.Is(err, dbos.ErrTimeout) {
		return CallOut{}, err
	}
	return dbos.RunAsStep(ctx, func(sctx context.Context) (CallOut, error) { return c.settle(sctx, in.ID) }, dbos.WithStepName("settle"))
}

// hand writes the hand-off for the connection's holder (town.yaml as the core loaded it). A runner
// may claim it until claim_by, 90% of CallQueued; it is due when a command claimed at the last
// moment would have used all its timeout. Both fit inside the call's own wait for the command.
func (c *Core) hand(ctx context.Context, in CommandIn) (time.Duration, error) {
	cn := c.Town.Connections[in.Connection]
	body, _ := json.Marshal(Handoff{CommandIn: in, Tool: cn.Tool, Context: cn.Context})
	claim := CallQueued * 9 / 10
	due := claim + time.Duration(in.TimeoutS)*time.Second
	_, err := c.Pool.Exec(ctx, `insert into town.handoffs (id, runner, body, claim_by, due) values ($1, $2, $3, now() + $4::interval, now() + $5::interval)
		on conflict (id) do nothing`, in.ID+".command", c.Town.Holder(in.Connection), body, claim.String(), due.String())
	return due, err
}

// settle is the hand-off's outcome, named by the runner that carried it; one still queued or
// claimed is lost.
func (c *Core) settle(ctx context.Context, call string) (CallOut, error) {
	var state, runner string
	var outcome []byte
	err := c.Pool.QueryRow(ctx, `with s as (update town.handoffs set state = 'lost' where id = $1 and state in ('queued','claimed') returning state)
		select coalesce((select state from s), h.state), h.runner, h.outcome from town.handoffs h where h.id = $1`, call+".command").Scan(&state, &runner, &outcome)
	if err != nil {
		return CallOut{}, err
	}
	var out CallOut
	if outcome != nil && json.Unmarshal(outcome, &out) == nil { // carried, or lost with the reason (its marker, a revoke)
		out.Runner = runner
		if state == "lost" {
			out.State = "lost"
		}
		return out, nil
	}
	return CallOut{State: "lost", Runner: runner, Rule: "runner " + runner + " did not carry it in time: it may have run, and is not run again"}, nil
}
