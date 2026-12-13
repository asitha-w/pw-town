package api

// Runners that carry calls over the API (docs/design/rings.md): the session registers one with a
// registration token, the runner exchanges it once for its credential, claims the hand-offs of the
// connections it holds and posts their outcome. Its credential reaches nothing else.

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/dbos-inc/dbos-transact-golang/dbos"
	"github.com/jackc/pgx/v5"

	"github.com/asitha-w/pw-town/internal/api/client"
	"github.com/asitha-w/pw-town/internal/flow"
	"github.com/asitha-w/pw-town/internal/town"
)

// InviteFor is how long a registration token works; ClaimWait how long a claim is held open when
// nothing is waiting: under any reverse proxy's timeout and under client.MaxWait.
var (
	InviteFor = time.Hour
	ClaimWait = 20 * time.Second
)

// selfRoute is a route of a runner's own credential: beside these it may call only whoami and its
// heartbeat, and the runner token may not call these (auth.go's guard).
func selfRoute(path string) bool {
	return path == "/v1/runners/self" || strings.HasPrefix(path, "/v1/runners/self/")
}

// unavailable is the caller of a token the core could not check (its database did not answer).
const unavailable = "unavailable"

// credentialPrincipal is the runner whose active credential tok is; it is seen now.
func (s *Server) credentialPrincipal(ctx context.Context, tok string) (client.Principal, bool) {
	if s.Pool == nil {
		return client.Principal{}, false
	}
	var name string
	err := s.Pool.QueryRow(ctx, `update town.runners set seen = now() where credential = $1 and state = 'active' returning name`, HashToken(tok)).Scan(&name)
	if err != nil {
		return client.Principal{Caller: map[bool]string{false: unavailable}[errors.Is(err, pgx.ErrNoRows)]}, false
	}
	return client.Principal{Caller: Runner, Runner: name}, true
}

// townRunner is town.yaml's entry for a runner that can hold a credential (local or remote).
func (s *Server) townRunner(name string) (town.Runner, bool) {
	i := slices.IndexFunc(s.Town.Runners, func(r town.Runner) bool { return r.Name == name && r.Where != "docker" })
	if i < 0 {
		return town.Runner{}, false
	}
	return s.Town.Runners[i], true
}

// selfRunner is the runner a request's credential names, or false after answering 403.
func (s *Server) selfRunner(w http.ResponseWriter, r *http.Request) (town.Runner, bool) {
	tr, ok := s.townRunner(Who(r).Runner)
	if !ok {
		fail(w, http.StatusForbidden, "only a runner's own credential does this, for a runner of town.yaml")
	}
	return tr, ok
}

// runnerInvite is POST /v1/runners/{name}/invite (session): a registration token for one runner,
// shown once; only its hash is kept. A runner revoked before is admitted again by joining with it.
func (s *Server) runnerInvite(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
	if _, ok := s.townRunner(name); !ok {
		fail(w, http.StatusNotFound, "no local or remote runner "+name+" in town.yaml (pw config add-runner)")
		return
	}
	inv := client.Invite{Runner: name, Token: NewToken("pwi_"), Until: time.Now().Add(InviteFor).UTC()}
	if _, err := s.Pool.Exec(r.Context(), `insert into town.runners (name, invite, invite_until) values ($1, $2, $3)
		on conflict (name) do update set invite = excluded.invite, invite_until = excluded.invite_until`, name, HashToken(inv.Token), inv.Until); err != nil {
		fail(w, http.StatusInternalServerError, err.Error())
		return
	}
	s.reply(w, r, http.StatusOK, inv)
}

// runnerJoin is POST /v1/runners/join (no token but the registration token in the body): the
// runner's credential, once. The registration token is spent whatever happens next; calls a
// runner of that name held claimed are lost (a runner that joins again cannot finish them).
func (s *Server) runnerJoin(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Token string `json:"token"`
	}
	if json.NewDecoder(http.MaxBytesReader(w, r.Body, 4<<10)).Decode(&in) != nil || !strings.HasPrefix(in.Token, "pwi_") {
		fail(w, http.StatusBadRequest, `body: {"token": "pwi_…"}`)
		return
	}
	out := client.Joined{Credential: NewToken("pwc_")}
	err := pgx.BeginFunc(r.Context(), s.Pool, func(tx pgx.Tx) error {
		if err := tx.QueryRow(r.Context(), `update town.runners set credential = $2, invite = null, invite_until = null, state = 'active', joined_at = now(),
			revoked_at = null, seen = now() where invite = $1 and invite_until > now() returning name`, HashToken(in.Token), HashToken(out.Credential)).Scan(&out.Runner); err != nil {
			return err
		}
		return s.loseClaimed(r.Context(), tx, out.Runner, "runner "+out.Runner+" joined again while it carried it: it may have run, and is not run again")
	})
	if errors.Is(err, pgx.ErrNoRows) {
		fail(w, http.StatusUnauthorized, "unknown, used or expired registration token: the session issues a new one (pw config runner-token)")
		return
	}
	if err != nil {
		fail(w, http.StatusInternalServerError, err.Error())
		return
	}
	s.reply(w, r, http.StatusOK, out)
}

// runnerRevoke is POST /v1/runners/{name}/revoke (session): its credential and any registration
// token stop working now, and the calls it had claimed are lost.
func (s *Server) runnerRevoke(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
	err := pgx.BeginFunc(r.Context(), s.Pool, func(tx pgx.Tx) error {
		tag, err := tx.Exec(r.Context(), `update town.runners set state = 'revoked', credential = null, invite = null, invite_until = null,
			revoked_at = now() where name = $1`, name)
		if err == nil && tag.RowsAffected() == 0 {
			err = pgx.ErrNoRows
		}
		if err != nil {
			return err
		}
		return s.loseClaimed(r.Context(), tx, name, "runner "+name+" was revoked while it carried it: it may have run, and is not run again")
	})
	if errors.Is(err, pgx.ErrNoRows) {
		fail(w, http.StatusNotFound, "runner "+name+" has never been registered")
		return
	}
	if err != nil {
		fail(w, http.StatusInternalServerError, err.Error())
		return
	}
	s.reply(w, r, http.StatusOK, map[string]string{"revoked": name})
}

// loseClaimed makes a runner's claimed hand-offs lost with why, and wakes their workflows, in tx.
func (s *Server) loseClaimed(ctx context.Context, tx pgx.Tx, runner, why string) error {
	rows, err := tx.Query(ctx, `update town.handoffs set state = 'lost', outcome = jsonb_build_object('state', 'lost', 'rule', $2::text)
		where runner = $1 and state = 'claimed' returning id`, runner, why)
	if err != nil {
		return err
	}
	ids, err := pgx.CollectRows(rows, pgx.RowTo[string])
	for _, id := range ids {
		if err == nil {
			err = dbos.Send(s.dbosCtx(), id, "lost", flow.MsgCarried, dbos.WithSendTransaction(tx), dbos.WithIdempotencyKey(id+":carried"))
		}
	}
	return err
}

// Runners is GET /v1/runners and the page's runners: each runner of town.yaml, its identity, what
// it holds, when it was last seen (its last request, or its newest heartbeat) and the calls waiting.
func (s *Server) Runners(ctx context.Context) ([]client.Runner, error) {
	out := []client.Runner{}
	for _, tr := range s.Town.Runners {
		x := client.Runner{Name: tr.Name, Where: tr.Where, Serves: tr.Serves, Holds: []string{}}
		for n := range s.Town.Held(tr.Name) {
			x.Holds = append(x.Holds, n)
		}
		slices.Sort(x.Holds)
		if err := s.Pool.QueryRow(ctx, `select coalesce((select state from town.runners where name = $1), ''), (select joined_at from town.runners where name = $1),
			(select max(t) from (select seen t from town.runners where name = $1 union all select (live->>'seen')::timestamptz from town.defs
				where kind = 'runner' and name = any($2)) x),
			(select count(*) from town.handoffs where runner = $1 and state = 'queued')`, tr.Name, tr.ExecutorIDs).Scan(&x.State, &x.JoinedAt, &x.Seen, &x.Waiting); err != nil {
			return nil, err
		}
		out = append(out, x)
	}
	return out, nil
}

func (s *Server) runnerList(w http.ResponseWriter, r *http.Request) {
	rs, err := s.Runners(r.Context())
	if err != nil {
		fail(w, http.StatusInternalServerError, err.Error())
		return
	}
	s.reply(w, r, http.StatusOK, rs)
}

// runnerSelf is GET /v1/runners/self (a runner's credential): what it holds.
func (s *Server) runnerSelf(w http.ResponseWriter, r *http.Request) {
	tr, ok := s.selfRunner(w, r)
	if !ok {
		return
	}
	h := client.Holding{Runner: tr.Name, Where: tr.Where, Serves: tr.Serves, Connections: map[string]client.HeldConnection{}}
	for n, cn := range s.Town.Held(tr.Name) {
		h.Connections[n] = client.HeldConnection{Tool: cn.Tool, Context: cn.Context, Check: cn.Check}
	}
	s.reply(w, r, http.StatusOK, h)
}

// runnerClaim is POST /v1/runners/self/claim (a runner's credential): the oldest call handed to
// it that it may still claim, claimed once; 204 after ClaimWait when there is none.
func (s *Server) runnerClaim(w http.ResponseWriter, r *http.Request) {
	tr, ok := s.selfRunner(w, r)
	if !ok {
		return
	}
	if !slices.Contains(tr.Serves, flow.QueueCalls) {
		fail(w, http.StatusForbidden, "runner "+tr.Name+" does not serve calls")
		return
	}
	// the body read to its end: only then does the server notice a runner that hung up, and end ctx
	io.Copy(io.Discard, http.MaxBytesReader(w, r.Body, 1<<10))
	ctx, cancel := context.WithTimeout(r.Context(), ClaimWait)
	defer cancel()
	for {
		var body []byte
		err := s.Pool.QueryRow(ctx, `update town.handoffs set state = 'claimed', claimed_at = now() where id = (select id from town.handoffs
			where runner = $1 and state = 'queued' and claim_by > now() order by at limit 1 for update skip locked) returning body`, tr.Name).Scan(&body)
		switch {
		case err == nil:
			w.Header().Set("Content-Type", "application/json")
			w.Write(body)
			return
		case !errors.Is(err, pgx.ErrNoRows) && ctx.Err() == nil:
			fail(w, http.StatusInternalServerError, err.Error())
			return
		}
		select {
		case <-ctx.Done():
			w.WriteHeader(http.StatusNoContent)
			return
		case <-time.After(300 * time.Millisecond):
		}
	}
}

// runnerOutcome is POST /v1/runners/self/handoffs/{id} (a runner's credential): how a call it
// claimed went. It is taken once, only while the call is still claimed by this runner, and wakes
// the command workflow in the same transaction; taken is false for an outcome that came too late
// (the call is lost) or again.
func (s *Server) runnerOutcome(w http.ResponseWriter, r *http.Request) {
	tr, ok := s.selfRunner(w, r)
	if !ok {
		return
	}
	var out flow.CallOut
	if json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(&out) != nil || !slices.Contains([]string{"done", "refused", "lost"}, out.State) {
		fail(w, http.StatusBadRequest, `body: {"state": "done|refused|lost", "exit_code", "stdout", "stderr", "rule"}`)
		return
	}
	id, taken := r.PathValue("id"), false
	err := pgx.BeginFunc(r.Context(), s.Pool, func(tx pgx.Tx) error {
		tag, err := tx.Exec(r.Context(), `update town.handoffs set state = case when $3 = 'lost' then 'lost' else 'done' end, outcome = $4
			where id = $1 and runner = $2 and state = 'claimed'`, id, tr.Name, out.State, out)
		if err != nil || tag.RowsAffected() == 0 {
			return err
		}
		taken = true
		return dbos.Send(s.dbosCtx(), id, out.State, flow.MsgCarried, dbos.WithSendTransaction(tx), dbos.WithIdempotencyKey(id+":carried"))
	})
	if err != nil {
		fail(w, http.StatusInternalServerError, err.Error())
		return
	}
	s.reply(w, r, http.StatusOK, map[string]bool{"taken": taken})
}

// waitingFor is why a call still running has not run: the runner it waits for and when that runner
// was last seen; "" when it is not waiting for one.
func (s *Server) waitingFor(ctx context.Context, call string) string {
	var runner string
	var seen *time.Time
	if s.Pool.QueryRow(ctx, `select h.runner, r.seen from town.handoffs h left join town.runners r on r.name = h.runner
		where h.id = $1 and h.state = 'queued'`, call+".command").Scan(&runner, &seen) != nil {
		return ""
	}
	if seen == nil {
		return "waiting for runner " + runner + ", which has never been seen"
	}
	return "waiting for runner " + runner + ", last seen " + seen.UTC().Format(time.RFC3339)
}
