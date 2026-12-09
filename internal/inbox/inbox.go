// Package inbox is the only code that writes town.inbox: one row for
// everything that waits on a person. It also sets what the town is doing on a Thread (its work),
// which a wait changes with it, and takes a Thread's seen mark away when a row for a person opens
// under it: there is something new to read.
package inbox

import (
	"cmp"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/dbos-inc/dbos-transact-golang/dbos"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/asitha-w/pw-town/internal/runes"
)

// Q is what the functions here write through: a dbos.Tx inside a workflow, or Pgx(tx) in a handler.
type Q = dbos.Querier

// ErrNotOpen: the row is not open (HTTP 409).
var ErrNotOpen = errors.New("not open")

// Kinds: what a row asks of the overseer. Every row for a person is one of them; the fourth kind,
// tell, is a message to a running worker (pw tell).
const (
	Approval  = "approval"  // approve something the town may not do on its own
	Merge     = "merge"     // a pull request is ready for the overseer to merge
	Direction = "direction" // the town needs the overseer's decision, plan, reply or hand to go on
)

// Actions are the kinds an answer may ask for: an answer with none puts nothing in the inbox.
var Actions = []string{Approval, Merge, Direction}

// Item is a row to open. There is no title field: the title comes from Title.
type Item struct {
	WaitKey, Thread, Kind, Addressee, Subject string
	// What picks the title when one kind and subject have several: plan, question, runner.
	What         string
	Body, Author string
	Options      []string
	Command      string // "{id}" is replaced by the row's id
	// TitleFacts fill the title template after the subject's id: names from code or town.yaml
	// (a tool, a connection, a gate rule), never text an agent wrote.
	TitleFacts    []string
	WfID, Message string // the workflow and DBOS message the reply goes to
	OnTimeout     string // none | assume | fail | deny
	Expires       time.Time
}

// Row is a row as the routes return it.
type Row struct {
	ID        string     `json:"id"`
	Thread    string     `json:"thread"`
	Kind      string     `json:"kind"`
	Addressee string     `json:"addressee"`
	Subject   string     `json:"subject"`
	Title     string     `json:"title"`
	Body      string     `json:"body"`
	Author    string     `json:"author"`
	Options   []string   `json:"options,omitempty"`
	Command   string     `json:"command,omitempty"`
	State     string     `json:"state"`
	CreatedAt time.Time  `json:"created_at"`
	ExpiresAt *time.Time `json:"expires_at,omitempty"`
	Reply     *string    `json:"reply,omitempty"`
	RepliedBy *string    `json:"replied_by,omitempty"`
	SeenAt    *time.Time `json:"seen_at,omitempty"`
	// Waits: a workflow waits on the reply (a plan, a question, a runner); otherwise the row is
	// closed by reading it (pw inbox done) or goes when its fact does.
	Waits bool `json:"waits,omitempty"`
	// What is what a waiting direction row waits for: plan, question or runner.
	What string `json:"what,omitempty"`
	// Short is its short id (N<n>) for a row for a person; About its Thread's title when the Thread
	// is not a standing one; Ask and Link what Shows gives.
	Short string `json:"short,omitempty"`
	About string `json:"about,omitempty"`
	Ask   string `json:"ask,omitempty"`
	Link  string `json:"link,omitempty"`
}

// titles: one template per kind and subject kind (or What); %s is the subject's id. Each opens
// with its kind, the word the overseer acts on.
var titles = map[string]string{
	"direction plan":     "Direction: investigation %s needs a plan",
	"direction question": "Direction: investigation %s asks you a question",
	"direction task":     "Direction: worker %s asks a question",
	"direction runner":   "Direction: investigation %s waits for a runner",
	"direction inv":      "Direction: investigation %s needs your decision",
	"direction notice":   "Direction: watch %s needs your decision",
	"merge inv":          "Merge: investigation %s has a pull request for you",
	"merge notice":       "Merge: watch %s has a pull request for you",
	"approval inv":       "Approval: investigation %s asks you to approve",
	"approval notice":    "Approval: watch %s asks you to approve",
	"approval call":      "Approval: refused call %s: %s on %s, rule %s",
	"approval def":       "Approval: %s",
	"approval config":    "Approval: power change #%s",
	"tell task":          "A message for worker %s",
}

// Title is the code-written title of a kind and subject ('inv:ik3m9q'); what, when set, stands
// for the subject's kind in picking it.
func Title(kind, what, subject string, facts ...string) (string, error) {
	sk, id, _ := strings.Cut(subject, ":")
	t, ok := titles[kind+" "+cmp.Or(what, sk)]
	if !ok {
		return "", fmt.Errorf("no title template for %s %s", kind, sk)
	}
	if !strings.Contains(t, "%s") {
		return t, nil
	}
	args := []any{id}
	for _, f := range facts {
		args = append(args, f)
	}
	if n := strings.Count(t, "%s"); len(args) != n {
		return "", fmt.Errorf("title %s %s takes %d facts, got %d", kind, sk, n-1, len(facts))
	}
	return runes.Cut(fmt.Sprintf(t, args...), 120, ""), nil
}

const crockford = "0123456789abcdefghjkmnpqrstvwxyz"

// NewID is prefix plus 6 Crockford base32 characters from crypto/rand.
func NewID(prefix string) string {
	b := make([]byte, 6)
	rand.Read(b)
	for i := range b {
		b[i] = crockford[int(b[i])%32]
	}
	return prefix + string(b)
}

// Open inserts the row under its semantic id (RowName, made free), or returns the id of the row
// already opened under its wait key.
func Open(ctx context.Context, q Q, it Item) (string, error) {
	title, err := Title(it.Kind, it.What, it.Subject, it.TitleFacts...)
	if err != nil {
		return "", err
	}
	it.Body = runes.Cut(it.Body, 4000, "")
	if it.OnTimeout == "" {
		it.OnTimeout = "none"
	}
	var opts, exp, wf, msg any
	if it.Options != nil {
		opts, _ = json.Marshal(it.Options)
	}
	if !it.Expires.IsZero() {
		exp = it.Expires
	}
	if it.WfID != "" {
		wf, msg = it.WfID, it.Message
	}
	var have string
	if err := q.QueryRow(ctx, `select id from town.inbox where wait_key = $1`, it.WaitKey).Scan(&have); err == nil {
		return have, nil
	}
	base := RowName(it.Kind, it.Subject, it.Thread)
	for range 5 {
		id, err := Free(ctx, q, "town.inbox", base)
		if err != nil {
			return "", err
		}
		res, err := q.Exec(ctx, `insert into town.inbox (id, wait_key, thread_id, kind, addressee, subject, title, body, author,
			options, command, wf_id, message, on_timeout, expires_at) values ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14,$15)
			on conflict do nothing`, id, it.WaitKey, it.Thread, it.Kind, it.Addressee, it.Subject, title, it.Body, it.Author,
			opts, strings.ReplaceAll(it.Command, "{id}", id), wf, msg, it.OnTimeout, exp)
		if err != nil {
			return "", err
		}
		if n, _ := res.RowsAffected(); n == 1 {
			if it.Addressee == "session" || it.Addressee == "overseer" {
				if _, err := q.Exec(ctx, `update town.threads set seen_at = null, seen_by = null
					where id = $1 and seen_at is not null`, it.Thread); err != nil {
					return "", err
				}
			}
			return id, nil
		}
		if err := q.QueryRow(ctx, `select id from town.inbox where wait_key = $1`, it.WaitKey).Scan(&have); err == nil {
			return have, nil
		}
		// another row took the id meanwhile: the next free one
	}
	return "", errors.New("inbox: no free id after 5 tries")
}

// Close marks an open row replied and, when a workflow waits on it, sends it the reply in the same
// transaction. tx is a pgx.Tx: Close runs in a handler, never in a workflow.
func Close(ctx context.Context, d dbos.Context, tx pgx.Tx, id, reply, by string) (Row, error) {
	var wf, msg *string
	err := tx.QueryRow(ctx, `update town.inbox set state = 'replied', reply = $2, replied_by = $3, replied_at = now()
		where id = $1 and state = 'open' returning wf_id, message`, id, reply, by).Scan(&wf, &msg)
	if errors.Is(err, pgx.ErrNoRows) {
		return Row{}, ErrNotOpen
	}
	if err != nil {
		return Row{}, err
	}
	if wf != nil && d != nil {
		if err := dbos.Send(d, *wf, reply, *msg, dbos.WithSendTransaction(tx), dbos.WithIdempotencyKey(id)); err != nil {
			return Row{}, err
		}
	}
	return Get(ctx, Pgx(tx), id)
}

// Expire sets the row of a wait key expired when it is still open.
func Expire(ctx context.Context, q Q, waitKey string) error {
	_, err := q.Exec(ctx, `update town.inbox set state = 'expired' where wait_key = $1 and state = 'open'`, waitKey)
	return err
}

// WithdrawSubject withdraws the open rows about one subject ('inv:<id>') that its work waits on,
// with why as the reply, when that work has ended. Its answer's row stays.
func WithdrawSubject(ctx context.Context, q Q, subject, why string) error {
	_, err := q.Exec(ctx, `update town.inbox set state = 'withdrawn', reply = $2 where subject = $1 and state = 'open'
		and wf_id is not null`, subject, why)
	return err
}

// WithdrawGone withdraws the open rows for a person under a Thread that nothing waits on, when the
// fact they are about is gone: the Thread is gone, or (keep set) its finding moved to another state
// and only the row under wait key keep still holds.
func WithdrawGone(ctx context.Context, q Q, thread, keep, why string) error {
	_, err := q.Exec(ctx, `update town.inbox set state = 'withdrawn', reply = $3 where thread_id = $1 and state = 'open'
		and wf_id is null and addressee in ('session', 'overseer') and split_part(subject, ':', 1) in ('inv', 'notice') and wait_key <> $2`, thread, keep, why)
	return err
}

// Tell is a message to a running task (pw tell).
type Tell struct {
	At   time.Time
	Text string
}

// TakeTells marks the open tell rows of an addressee ('task:<task id>') delivered and returns
// them, oldest first: each is delivered once.
func TakeTells(ctx context.Context, q Q, addressee string) ([]Tell, error) {
	rows, err := q.Query(ctx, `update town.inbox set state = 'replied', reply = 'delivered', replied_by = 'task', replied_at = now()
		where addressee = $1 and kind = 'tell' and state = 'open' returning created_at, body`, addressee)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Tell
	for rows.Next() {
		var t Tell
		if err := rows.Scan(&t.At, &t.Text); err != nil {
			return nil, err
		}
		out = append(out, t)
	}
	slices.SortFunc(out, func(a, b Tell) int { return a.At.Compare(b.At) })
	return out, rows.Err()
}

// ExpireTells expires the tells still open for a task that has ended.
func ExpireTells(ctx context.Context, q Q, addressee string) error {
	_, err := q.Exec(ctx, `update town.inbox set state = 'expired' where addressee = $1 and kind = 'tell' and state = 'open'`, addressee)
	return err
}

const cols = `id, thread_id, kind, addressee, subject, title, body, author, options, coalesce(command,''), state, created_at,
	expires_at, reply, replied_by, seen_at, wf_id is not null, ` + WhatSQL + `, ` + ShortSQL + `,
	coalesce((select t.title from town.threads t where t.id = thread_id and not t.standing), ''),
	coalesce((select t.key from town.threads t where t.id = thread_id), '')`

// ShortSQL is a row's short id in SQL, in a query on town.inbox (id is the row's).
const ShortSQL = `coalesce((select s.short from town.short_ids s where s.kind = 'inbox' and s.ref = id), '')`

// WhatSQL is Row.What in SQL: from the message a waiting row's reply goes on.
const WhatSQL = `case when message = 'plan' then 'plan' when message = 'runner' then 'runner'
	when message like 'reply:%' then 'question' else '' end`

func scan(r interface{ Scan(...any) error }) (Row, error) {
	var x Row
	var opts []byte
	var key string
	err := r.Scan(&x.ID, &x.Thread, &x.Kind, &x.Addressee, &x.Subject, &x.Title, &x.Body, &x.Author, &opts, &x.Command,
		&x.State, &x.CreatedAt, &x.ExpiresAt, &x.Reply, &x.RepliedBy, &x.SeenAt, &x.Waits, &x.What, &x.Short, &x.About, &key)
	if len(opts) > 0 {
		json.Unmarshal(opts, &x.Options)
	}
	if x.Kind != "tell" {
		x.Ask, x.Link, x.Command = Shows(x.ID, x.Kind, x.Subject, x.Title, x.Body, x.Command, key, x.Waits)
	}
	return x, err
}

// PlanMore opens the body of a plan row that asks the overseer to confirm the Mayor's next round.
const PlanMore = "The Mayor wants another round"

var rePull = regexp.MustCompile(`https?://[^\s<>"'()]+/pull/[0-9]+`)

// Shows is what a row shows beyond its code-written title, from its kind, subject, body and its
// Thread's key: ask, the one line it asks (the question, the round to confirm, the answer's or the
// notice's first line, what an approval approves); link, the pull request a merge is about (in its
// body, else its Thread's key); and the command that answers it: pw plan ok for a round to confirm,
// pw inbox done for what an answer or a watch asks (the overseer does it, then says so), the stored
// command otherwise. ask and link come from text an agent or a script wrote: data.
func Shows(id, kind, subject, title, body, command, key string, waits bool) (ask, link, cmd string) {
	sk, sid, _ := strings.Cut(subject, ":")
	ask = strings.TrimPrefix(strings.TrimSpace(body), "The worker's question: ")
	ask, _, _ = strings.Cut(ask, "\n")
	if kind == Approval && sk != "inv" && sk != "notice" { // a definition, a refused call, a power change: its title says it
		_, ask, _ = strings.Cut(title, ": ")
	}
	if kind == Merge {
		link = cmp.Or(rePull.FindString(body), rePull.FindString(key))
	}
	switch {
	case waits && strings.HasPrefix(body, PlanMore):
		command = "pw plan ok " + sid
	case !waits && (sk == "inv" || sk == "notice"):
		command = "pw inbox done " + id
	}
	return runes.Cut(strings.TrimSpace(ask), 200, "…"), link, command
}

// Get is one row.
func Get(ctx context.Context, q Q, id string) (Row, error) {
	return scan(q.QueryRow(ctx, `select `+cols+` from town.inbox where id = $1`, id))
}

// Filter picks rows: addressees, open only or also closed in the last 7 days, newer than Since,
// of one Thread.
type Filter struct {
	Addressees []string
	All        bool
	Since      time.Time
	Thread     string
}

// List is the rows of f, oldest first.
func List(ctx context.Context, q Q, f Filter) ([]Row, error) {
	if f.Addressees == nil {
		f.Addressees = []string{}
	}
	rows, err := q.Query(ctx, `select `+cols+` from town.inbox
		where (cardinality($1::text[]) = 0 or addressee = any($1))
		  and (state = 'open' or ($2 and created_at > now() - interval '7 days'))
		  and created_at > $3 and ($4 = '' or thread_id = $4)
		order by created_at, id`, f.Addressees, f.All, f.Since, f.Thread)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Row{}
	for rows.Next() {
		x, err := scan(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, x)
	}
	return out, rows.Err()
}

// SetThreadWork says what the town is doing on a Thread: idle, investigating or waiting (on a
// person). The standing Town Health never changes.
func SetThreadWork(ctx context.Context, q Q, threadID, work string) error {
	_, err := q.Exec(ctx, `update town.threads set work = $2 where id = $1 and not standing`, threadID, work)
	return err
}

// Pgx adapts a pgx transaction or pool to Q.
func Pgx(p PgxQ) Q { return pgxQ{p} }

// PgxQ is what pgx.Tx and *pgxpool.Pool have in common.
type PgxQ interface {
	Exec(context.Context, string, ...any) (pgconn.CommandTag, error)
	Query(context.Context, string, ...any) (pgx.Rows, error)
	QueryRow(context.Context, string, ...any) pgx.Row
}

type pgxQ struct{ p PgxQ }

type pgxResult struct{ t pgconn.CommandTag }

func (r pgxResult) RowsAffected() (int64, error) { return r.t.RowsAffected(), nil }

type pgxRows struct{ pgx.Rows }

func (r pgxRows) Close() error { r.Rows.Close(); return nil }

func (q pgxQ) Exec(ctx context.Context, s string, a ...any) (dbos.Result, error) {
	t, err := q.p.Exec(ctx, s, a...)
	return pgxResult{t}, err
}

func (q pgxQ) Query(ctx context.Context, s string, a ...any) (dbos.Rows, error) {
	r, err := q.p.Query(ctx, s, a...)
	if err != nil {
		return nil, err
	}
	return pgxRows{r}, nil
}

func (q pgxQ) QueryRow(ctx context.Context, s string, a ...any) dbos.Row {
	return q.p.QueryRow(ctx, s, a...)
}
