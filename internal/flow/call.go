package flow

// The broker: every command that reaches a system with a connection's login is a call workflow on
// the core. It checks the command, writes its record, has the runner that holds the connection run
// it (the command workflow, queue calls, handoff.go) and completes the record. The agent never records its own calls.

import (
	"cmp"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/dbos-inc/dbos-transact-golang/dbos"

	"github.com/asitha-w/pw-town/internal/api/client"
	"github.com/asitha-w/pw-town/internal/guard"
	"github.com/asitha-w/pw-town/internal/runes"
	"github.com/asitha-w/pw-town/internal/town"
)

// CallIn is a brokered command as the core received it. Who asked comes from the caller's token,
// never from the request: By (session, worker, mayor, watch, or work: a Work following its change), its run and Work, and the
// connections its step holds (the session holds every one).
type CallIn struct {
	ID         string   `json:"id"`
	By         string   `json:"by"`
	Run        string   `json:"run"` // the asking run's workflow id; "session" for the session
	Work       string   `json:"work,omitempty"`
	Uses       []string `json:"uses,omitempty"`
	Connection string   `json:"connection,omitempty"`
	Argv       []string `json:"argv"`             // the tool first
	Reason     string   `json:"reason,omitempty"` // the caller's words, recorded
	Folder     string   `json:"folder,omitempty"` // a worker's folder, relative to its work folder
	TimeoutS   int      `json:"timeout_s"`
	WorkFolder string   `json:"work_folder,omitempty"` // the name of a worker's work folder (town.RunFolder)
}

// CommandIn is what a local runner runs: the argv as one connection, in a worker run's work folder
// (Run "": none). Measure: only read what it acts on (runner.Covers).
type CommandIn struct {
	ID         string   `json:"id"`
	Run        string   `json:"run,omitempty"`
	Connection string   `json:"connection"`
	Argv       []string `json:"argv"`
	Folder     string   `json:"folder,omitempty"`
	TimeoutS   int      `json:"timeout_s"`
	Measure    bool     `json:"measure,omitempty"`
	Covers     []Cover  `json:"covers"` // a leave's (the runner refuses when they differ); null: no leave
}

// Cover is one thing a command acts on, by content (runner.Covers): a file in the work folder, or
// the commits git pushes.
type Cover struct {
	Name string `json:"name"`
	Sha  string `json:"sha256"`
	Text string `json:"text,omitempty"` // a short text file's content, for the overseer to read
}

// CallOut is how a call went. State: running (in the record until it ends), done, refused (Rule
// says why) or lost (no runner finished it). A change (not a read) says what it counts as on its
// connection (Needs), the level it was judged at with the evidence, and the overseer's leave that
// carried it, if one did.
type CallOut struct {
	Connection string        `json:"connection,omitempty"`
	State      string        `json:"state"`
	Rule       string        `json:"rule,omitempty"`
	Change     bool          `json:"change,omitempty"`
	Needs      string        `json:"needs,omitempty"`
	Level      *client.Level `json:"level,omitempty"`
	Leave      string        `json:"leave,omitempty"`
	Covers     []Cover       `json:"covers,omitempty"` // a measure's, or the leave's that carried it
	Runner     string        `json:"runner,omitempty"` // the runner that carried it, or did not in time
	ExitCode   *int          `json:"exit_code,omitempty"`
	Stdout     string        `json:"stdout,omitempty"`
	Stderr     string        `json:"stderr,omitempty"`
}

// CallQueued is how long a call may wait for the runner that holds its connection before it is lost.
var CallQueued = 2 * time.Minute

// NewCallID is call-<ulid-like>: time-ordered, 26 base32 characters.
func NewCallID() string {
	const alphabet = "0123456789abcdefghjkmnpqrstvwxyz"
	ms := uint64(time.Now().UnixMilli())
	b := make([]byte, 26)
	for i := 9; i >= 0; i-- {
		b[i] = alphabet[ms&31]
		ms >>= 5
	}
	r := make([]byte, 16)
	rand.Read(r)
	for i := 10; i < 26; i++ {
		b[i] = alphabet[int(r[i-10])%32]
	}
	return "call-" + string(b)
}

// StartCall starts a call workflow on the core queue; its id is the call's.
func (c *Core) StartCall(in CallIn) error {
	_, err := dbos.RunWorkflow(c.F.Ctx, c.call, in, dbos.WithWorkflowID(in.ID), dbos.WithQueue(c.F.Queues[QueueCore]),
		dbos.WithWorkflowAttributes(attrs(WfCall, in.Work, map[string]any{"run": in.Run})))
	return err
}

// AwaitCall waits up to wait for a call; false when it is still running.
func (c *Core) AwaitCall(id string, wait time.Duration) (CallOut, bool, error) {
	h, err := dbos.RetrieveWorkflow[CallOut](c.F.Ctx, id)
	if err != nil {
		return CallOut{}, false, ErrNoWorkflow
	}
	out, err := h.GetResult(dbos.WithHandleTimeout(max(wait, time.Millisecond)))
	if errors.Is(err, dbos.ErrTimeout) {
		return CallOut{State: "running"}, false, nil
	}
	return out, err == nil, err
}

// call is one brokered command: check, record the intent (or the refusal), run it on a local
// runner, record how it went. A command the runner did not finish (no runner took it in time, it
// was cancelled, or its runner died while it ran) is recorded lost and never run again.
func (c *Core) call(ctx dbos.Context, in CallIn) (CallOut, error) {
	out, err := dbos.RunAsStep(ctx, func(sctx context.Context) (CallOut, error) { return c.checkCall(sctx, in) }, dbos.WithStepName("check"))
	if err != nil {
		return out, err
	}
	in.Connection = out.Connection
	if _, err := dbos.RunAsStep(ctx, func(sctx context.Context) (bool, error) { return true, c.recordCall(sctx, in, out) },
		dbos.WithStepName("record")); err != nil {
		return out, err
	}
	folder := "" // only a worker has a work folder
	if in.By == "worker" || in.By == "citizen" {
		folder = cmp.Or(in.WorkFolder, in.Run) // a call started before work folders had their own names: the run
	}
	cmd := CommandIn{ID: in.ID, Run: folder, Connection: in.Connection, Argv: in.Argv, Folder: in.Folder, TimeoutS: in.TimeoutS, Covers: out.Covers}
	if out.State == "refused" {
		// a change refused for the Work's level may be put to the overseer: the runner reads now, while
		// the worker's folder exists, what a leave for it would cover
		if measure, err := dbos.Patch(ctx, "leave-covers"); err != nil || !measure || out.Level == nil || folder == "" {
			return out, err
		}
		cmd.ID, cmd.Measure, cmd.TimeoutS = in.ID+".measure", true, 10
	}
	out, err = c.carried(ctx, in, cmd, out)
	if err != nil || cmd.Measure {
		return out, err
	}
	out.Connection = in.Connection
	_, err = dbos.RunAsStep(ctx, func(sctx context.Context) (bool, error) { return true, c.completeCall(sctx, in.ID, out) },
		dbos.WithStepName("complete"))
	return out, err
}

// carried is a command handed to the runner that holds its connection and its outcome; one no
// runner finished is lost. A measure's outcome goes into the refused call's record (covers), and
// the call stays refused.
func (c *Core) carried(ctx dbos.Context, in CallIn, cmd CommandIn, refused CallOut) (CallOut, error) {
	timeout := time.Duration(cmd.TimeoutS)*time.Second + CallQueued
	h, err := dbos.Enqueue[CallOut](ctx, QueueCalls, WfCommand, cmd, dbos.WithEnqueueWorkflowID(cmd.ID+".command"), dbos.WithEnqueueTimeout(timeout),
		dbos.WithEnqueueAttributes(attrs(WfCommand, in.Work, map[string]any{"run": in.Run, "connection": in.Connection})))
	var out CallOut
	if err == nil {
		out, err = h.GetResult(dbos.WithHandleTimeout(timeout + time.Minute))
	}
	if err != nil {
		if _, cerr := dbos.RunAsStep(ctx, func(context.Context) (string, error) {
			return "", dbos.CancelWorkflow(c.F.Ctx, cmd.ID+".command")
		}, dbos.WithStepName("cancel")); cerr != nil {
			return out, cerr
		}
		out = CallOut{State: "lost", Rule: "no runner finished it: " + err.Error()}
	}
	if !cmd.Measure {
		return out, nil
	}
	_, err = dbos.RunAsStep(ctx, func(sctx context.Context) (bool, error) {
		covers := []byte("null") // nothing measured: no leave can be given for it
		if out.State == "done" {
			covers, _ = json.Marshal(append([]Cover{}, out.Covers...))
		}
		_, err := c.Pool.Exec(sctx, `update town.record set body = body || jsonb_build_object('covers', $2::jsonb) where kind = $3 and labels->>'call' = $1`,
			in.ID, covers, RecordCall)
		return true, err
	}, dbos.WithStepName("covers"))
	return refused, err
}

// checkCall is what the core decides before anything runs, in order: the kill switch, the
// connection (one the caller holds), the command (guard.Command: its first word and git's shape),
// the connection's never list, its namespaces, then read or change (docs/design/levels.md): a read is carried; a
// change through a read-only connection never; the overseer's own; one the Work has leave for; one
// its level reaches. It names the connection in every outcome it can.
func (c *Core) checkCall(ctx context.Context, in CallIn) (CallOut, error) {
	refuse := func(cn, f string, a ...any) (CallOut, error) {
		return CallOut{Connection: cn, State: "refused", Rule: fmt.Sprintf(f, a...)}, nil
	}
	var stopped, all bool
	if err := c.Pool.QueryRow(ctx, `select `+Stopped+`, coalesce((select (doc->>'all')::boolean from town.defs
		where kind = 'setting' and name = 'stopped'), false)`).Scan(&stopped, &all); err != nil {
		return CallOut{}, err
	}
	if stopped && (in.By != "session" || all) {
		return refuse(in.Connection, "the town is stopped (pw stop): no command runs until pw start")
	}
	held := in.Uses
	if in.By == "session" {
		held = nil
		for n := range c.Town.Connections {
			held = append(held, n)
		}
		slices.Sort(held)
	}
	name := in.Connection
	if name == "" {
		var found []string
		for _, n := range held {
			if t := c.Town.Connections[n].Tool; t == in.Argv[0] || t == "gh" && in.Argv[0] == "git" {
				found = append(found, n)
			}
		}
		if len(found) != 1 {
			return refuse("", "name the connection (--connection): %d of the connections you hold run %s (%s)", len(found), in.Argv[0], strings.Join(found, ", "))
		}
		name = found[0]
	}
	cn, ok := c.Town.Connections[name]
	switch {
	case !ok:
		return refuse("", "the town has no connection %s", name)
	case !slices.Contains(held, name):
		return refuse(name, "your step does not hold the connection %s (it holds: %s)", name, strings.Join(held, ", "))
	}
	if rule := guard.Command(cn.Tool, in.Argv); rule != "" {
		return refuse(name, "%s", rule)
	}
	if _, never := cn.Terms(); guard.Never(in.Argv, never) != "" {
		return refuse(name, "never: %s", guard.Never(in.Argv, never))
	}
	change := !guard.Read(cn.Tool, in.Argv, cn.Reads)
	if rule := guard.Namespaces(in.Argv, cn.Namespaces, change); rule != "" {
		return refuse(name, "%s", rule)
	}
	out := CallOut{Connection: name, State: "running", Change: change, Needs: cn.Count()}
	switch {
	case !out.Change:
		out.Needs = ""
		return out, nil
	case out.Needs == town.ChangesNone:
		out.State, out.Rule = "refused", "this is a change, and "+name+" is read only (changes: none): no level and no leave changes anything through it"
		return out, nil
	case in.By == "work":
		out.State, out.Rule = "refused", "a Work follows its change with reads only"
		return out, nil
	case in.By == "session":
		out.Level = &client.Level{Level: "operator", Why: "the overseer's own pw x"}
		return out, nil
	}
	lv, err := c.workLevel(ctx, in.Work)
	out.Level = &lv
	if err == nil && Rank(lv.Level) < Rank(out.Needs) {
		out.Leave, out.Covers, err = c.useLeave(ctx, in, name)
	}
	if err != nil || out.Leave != "" || Rank(lv.Level) >= Rank(out.Needs) {
		return out, err
	}
	out.State, out.Rule = "refused", fmt.Sprintf("a change through %s counts as %s; this Work is at %s (%s). Put it to the overseer: "+
		"pw question --leave %s \"<what it changes and why>\" --notes \"<what you established>\"", name, out.Needs, lv.Level, lv.Why, in.ID)
	return out, nil
}

// recordCall writes the call's record once (a replay writes nothing more): who asked, the
// connection and the agreement in force (town.connections.id), and what was asked.
func (c *Core) recordCall(ctx context.Context, in CallIn, out CallOut) error {
	tool := in.Argv[0]
	if !slices.Contains([]string{"kubectl", "az", "gh", "git", "gcx"}, tool) {
		tool = "other"
	}
	body, _ := json.Marshal(map[string]any{"tool": in.Argv[0], "argv": in.Argv[1:], "reason": in.Reason, "folder": in.Folder, "rule": out.Rule,
		"level": out.Level})
	level := ""
	if out.Level != nil {
		level = out.Level.Level
	}
	_, err := c.Pool.Exec(ctx, `insert into town.record (kind, name, run, work, labels, body)
		select $1, $2, $3, nullif($4, ''), jsonb_strip_nulls(jsonb_build_object('call', $5::text, 'connection', nullif($6, ''),
			'agreement', (select id from town.connections c where c.name = $6 and c.state = 'active'), 'tool', $7::text,
			'refused', $8::text, 'state', $9::text, 'change', $11::text, 'needs', nullif($12, ''), 'level', nullif($13, ''),
			'leave', nullif($14, ''))), $10
		where not exists (select 1 from town.record where kind = $1 and labels->>'call' = $5)`,
		RecordCall, in.By, in.Run, in.Work, in.ID, out.Connection, tool, map[bool]string{true: "yes", false: "no"}[out.State == "refused"],
		out.State, body, changeLabel(out), out.Needs, level, out.Leave)
	return err
}

// changeLabel is yes for a change, no for a read, "" for a call refused before it was told apart.
func changeLabel(out CallOut) string {
	switch {
	case out.Change:
		return "yes"
	case out.State == "refused":
		return ""
	}
	return "no"
}

// completeCall writes how the call went into its record; its exit code also as a label, which no
// upkeep clears (a level reads it: changed).
func (c *Core) completeCall(ctx context.Context, id string, out CallOut) error {
	body, _ := json.Marshal(map[string]any{"exit_code": out.ExitCode, "rule": out.Rule,
		"stdout": runes.Cut(out.Stdout, 64<<10, "…"), "stderr": runes.Cut(out.Stderr, 16<<10, "…")})
	_, err := c.Pool.Exec(ctx, `update town.record set labels = labels || jsonb_strip_nulls(jsonb_build_object('state', $2::text, 'refused', $3::text,
		'runner', nullif($6, ''), 'exit', $4::jsonb->>'exit_code')), body = coalesce(body, '{}') || $4 where kind = $5 and labels->>'call' = $1`,
		id, out.State, map[bool]string{true: "yes", false: "no"}[out.State == "refused"], body, RecordCall, out.Runner)
	return err
}
