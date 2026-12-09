package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/asitha-w/pw-town/internal/api/client"
	"github.com/asitha-w/pw-town/internal/flow"
	"github.com/asitha-w/pw-town/internal/inbox"
	"github.com/asitha-w/pw-town/internal/runes"
	"github.com/asitha-w/pw-town/internal/town"
	"github.com/asitha-w/pw-town/internal/watch"
)

// Def is one version of a definition: proposed by the Mayor, activated only by
// the overseer's approval, versioned by name.
type Def struct {
	Kind       string          `json:"kind"`
	Name       string          `json:"name"`
	Version    int             `json:"version"`
	Body       string          `json:"body"`
	Doc        json.RawMessage `json:"doc"`
	State      string          `json:"state"`
	Trial      json.RawMessage `json:"trial,omitempty"`
	By         string          `json:"by"`
	At         time.Time       `json:"at"`
	ApprovedAt *time.Time      `json:"approved_at,omitempty"`
}

// defCols are a Def's columns from town.defs d; its trial is its version's newest trial record.
const defCols = `kind, name, version, body, doc, state, (select jsonb_build_object('run', r.run, 'ok', r.labels->>'outcome' = 'ok',
	'findings', r.measures->'findings', 'output', r.body->'output', 'error', r.body->'error', 'at', r.at) from town.record r where r.kind = 'watch'
	and r.name = d.name and r.labels->>'run' = 'trial' and r.labels->>'version' = d.version::text order by r.id desc limit 1),
	by, at, (live->>'approved_at')::timestamptz`

func scanDef(row pgx.Row) (Def, error) {
	var d Def
	err := row.Scan(&d.Kind, &d.Name, &d.Version, &d.Body, &d.Doc, &d.State, &d.Trial, &d.By, &d.At, &d.ApprovedAt)
	return d, err
}

// defPropose stores a watch or a job as the next version of its name, in state proposed. An older
// proposal still waiting is retired: only the newest proposal can be approved. A watch's approval
// row opens after its trial; a job has no script to try, so its row opens now.
func (s *Server) defPropose(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Kind string `json:"kind"`
		Body string `json:"body"`
	}
	if json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(&in) != nil || in.Body == "" {
		fail(w, http.StatusBadRequest, `body: {"kind"?: "watch" | "job", "body": "<the watch script or the job file>"}`)
		return
	}
	var spec any
	var name, ask string
	var err error
	if in.Kind == town.JobKind {
		var j town.Job
		j, err = town.ParseJob(in.Body, s.Town)
		spec, name = j, j.Name
		ask = fmt.Sprintf("A job: every %s a worker of role %s works on this goal, on its own Thread (th-j-%s).\n%s", j.Every, j.Role, j.Name, j.Goal)
	} else {
		in.Kind = town.WatchKind
		var ws *watch.Spec
		if ws, err = watch.Parse(in.Body); err == nil {
			spec, name = ws, ws.Name
		}
	}
	if err != nil {
		fail(w, http.StatusBadRequest, err.Error())
		return
	}
	doc, _ := json.Marshal(spec)
	ctx := r.Context()
	tx, err := s.Pool.Begin(ctx)
	if err != nil {
		fail(w, http.StatusServiceUnavailable, err.Error())
		return
	}
	defer tx.Rollback(ctx)
	if _, err := tx.Exec(ctx, `select pg_advisory_xact_lock(hashtext('defs:' || $1 || '/' || $2))`, in.Kind, name); err != nil {
		fail(w, http.StatusInternalServerError, err.Error())
		return
	}
	var same bool // the same body as the newest version: nothing new to approve
	if err := tx.QueryRow(ctx, `select body = $3 and state <> 'rejected' from town.defs where kind = $1 and name = $2 order by version desc limit 1`,
		in.Kind, name, in.Body).Scan(&same); err != nil && !errors.Is(err, pgx.ErrNoRows) { // no rows: the first version
		fail(w, http.StatusInternalServerError, err.Error())
		return
	}
	if !same {
		if _, err := tx.Exec(ctx, `update town.defs set state = 'retired' where kind = $1 and name = $2 and state = 'proposed'`, in.Kind, name); err != nil {
			fail(w, http.StatusInternalServerError, err.Error())
			return
		}
		if err := withdrawApprovals(ctx, tx, in.Kind, name); err != nil {
			fail(w, http.StatusInternalServerError, err.Error())
			return
		}
		if _, err := tx.Exec(ctx, `insert into town.defs (kind, name, version, body, doc, state, by)
			values ($1, $2, coalesce((select max(version) from town.defs where kind = $1 and name = $2), 0) + 1, $3, $4, 'proposed', $5)`,
			in.Kind, name, in.Body, doc, Who(r).Caller); err != nil {
			fail(w, http.StatusInternalServerError, err.Error())
			return
		}
	}
	d, err := scanDef(tx.QueryRow(ctx, `select `+defCols+` from town.defs d where kind = $1 and name = $2 order by version desc limit 1`, in.Kind, name))
	if err == nil && ask != "" && !same {
		subject := fmt.Sprintf("def:%s/%s@%d", d.Kind, d.Name, d.Version)
		_, err = inbox.Open(ctx, inbox.Pgx(tx), inbox.Item{WaitKey: subject, Thread: "th-health", Kind: "approval", Addressee: "overseer",
			Subject: subject, Body: ask, Author: "core", Command: "pw job approve " + d.Name})
	}
	if err == nil {
		err = tx.Commit(ctx)
	}
	if err != nil {
		fail(w, http.StatusInternalServerError, err.Error())
		return
	}
	s.reply(w, r, http.StatusOK, d)
}

// defList is the live or newest version of each definition; ?all=1 for every version.
func (s *Server) defList(w http.ResponseWriter, r *http.Request) {
	q := `select distinct on (kind, name) ` + defCols + ` from town.defs d where kind in ('watch', 'role', 'job')
		order by kind, name, (state in ('active','paused')) desc, version desc`
	if r.URL.Query().Get("all") != "" {
		q = `select ` + defCols + ` from town.defs d where kind in ('watch', 'role', 'job') order by kind, name, version desc`
	}
	rows, err := s.Pool.Query(r.Context(), q)
	if err != nil {
		fail(w, http.StatusInternalServerError, err.Error())
		return
	}
	ds, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (Def, error) { return scanDef(row) })
	if err != nil {
		fail(w, http.StatusInternalServerError, err.Error())
		return
	}
	s.reply(w, r, http.StatusOK, ds)
}

// WatchState is a watch's last tick (its newest watch record), its backoff (live) and its live Threads.
type WatchState struct {
	Version     int        `json:"version"`
	LastRun     *string    `json:"last_run"`
	LastRunAt   *time.Time `json:"last_run_at"`
	LastOK      *bool      `json:"last_ok"`
	LastError   *string    `json:"last_error"`
	LastOutput  *string    `json:"last_output"`
	Failures    int        `json:"failures"`
	DelayS      int        `json:"delay_s"`
	LiveThreads int        `json:"live_threads"`
}

// defGet is one definition: every version (newest first), and for a watch its state and last runs.
func (s *Server) defGet(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	kind, name := r.PathValue("kind"), r.PathValue("name")
	rows, err := s.Pool.Query(ctx, `select `+defCols+` from town.defs d where kind = $1 and name = $2 order by version desc`, kind, name)
	if err != nil {
		fail(w, http.StatusInternalServerError, err.Error())
		return
	}
	ds, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (Def, error) { return scanDef(row) })
	if err != nil || len(ds) == 0 {
		fail(w, http.StatusNotFound, "no such definition")
		return
	}
	out := struct {
		Versions []Def             `json:"versions"`
		State    *WatchState       `json:"state"`
		Runs     []client.WatchRun `json:"runs"`
	}{Versions: ds, Runs: []client.WatchRun{}}
	var st WatchState
	if kind == town.WatchKind && s.Pool.QueryRow(ctx, `select (r.labels->>'version')::int, r.run, r.at, r.labels->>'outcome' = 'ok', r.body->>'error', r.body->>'output',
		coalesce((d.live->>'failures')::int, 0), coalesce((d.live->>'delay_s')::int, 0),
		(select count(*) from town.threads where watch = $2 and not standing and gone_at is null)
		from town.record r left join town.defs d on d.kind = 'watch' and d.name = r.name and d.state in ('active', 'paused')
		where r.kind = $1 and r.name = $2 and r.labels->>'run' = 'tick' order by r.at desc, r.id desc limit 1`, flow.RecordWatch, name).Scan(
		&st.Version, &st.LastRun, &st.LastRunAt, &st.LastOK, &st.LastError, &st.LastOutput, &st.Failures, &st.DelayS, &st.LiveThreads) == nil {
		out.State = &st
	}
	if rs, err := s.watchRuns(ctx, name); err == nil && kind == town.WatchKind {
		out.Runs = rs
	}
	s.reply(w, r, http.StatusOK, out)
}

// defActivate is the overseer's approval of def:<kind>/<name>@<version>: it makes that version
// active and retires the one it replaces.
func (s *Server) defActivate(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Version int `json:"version"`
	}
	if json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<16)).Decode(&in) != nil || in.Version < 1 {
		fail(w, http.StatusBadRequest, `body: {"version": n}`)
		return
	}
	s.setDefState(w, r, r.PathValue("kind"), r.PathValue("name"), in.Version, []string{"proposed"}, "active", true)
}

// defPause, defResume, defReject: state changes that give the town no more reach.
func (s *Server) defPause(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Reason string `json:"reason"`
	}
	json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<12)).Decode(&in)
	s.steered(w, r, "pause", controlRun(r.PathValue("kind"), r.PathValue("name")), func(w http.ResponseWriter) string {
		s.setDefState(w, r, r.PathValue("kind"), r.PathValue("name"), 0, []string{"active"}, "paused", false)
		return flow.WfSchedule
	}, runes.Cut(strings.Join(strings.Fields(in.Reason), " "), 200, "…"))
}

// paused is when a watch or a job was paused, with the words given, from the newest pause
// control record (only your session may pause); nil when none is kept (older than
// limits.record_days).
func (s *Server) paused(ctx context.Context, kind, name string) *client.Paused {
	var p client.Paused
	if s.Pool.QueryRow(ctx, `select at, coalesce(labels->>'note', '') from town.record where kind = $1 and name = 'pause'
		and run = $2 and labels->>'outcome' = 'done' order by id desc limit 1`, flow.RecordControl, kind+":"+name).Scan(&p.At, &p.Note) != nil {
		return nil
	}
	return &p
}

func (s *Server) defResume(w http.ResponseWriter, r *http.Request) {
	s.steered(w, r, "resume", controlRun(r.PathValue("kind"), r.PathValue("name")), func(w http.ResponseWriter) string {
		s.setDefState(w, r, r.PathValue("kind"), r.PathValue("name"), 0, []string{"paused"}, "active", false)
		return flow.WfSchedule
	})
}

func (s *Server) defReject(w http.ResponseWriter, r *http.Request) {
	s.setDefState(w, r, r.PathValue("kind"), r.PathValue("name"), 0, []string{"proposed"}, "rejected", false)
}

// setDefState moves a version (0: the newest in one of from) to state. An approval
// retires the live version it replaces. The mirror in <town>/watches follows the live body.
func (s *Server) setDefState(w http.ResponseWriter, r *http.Request, kind, name string, version int, from []string, state string, approve bool) {
	ctx := r.Context()
	tx, err := s.Pool.Begin(ctx)
	if err != nil {
		fail(w, http.StatusServiceUnavailable, err.Error())
		return
	}
	defer tx.Rollback(ctx)
	d, err := scanDef(tx.QueryRow(ctx, `select `+defCols+` from town.defs d where kind = $1 and name = $2
		and ($3 = 0 or version = $3) and state = any($4) order by version desc limit 1 for update`, kind, name, version, from))
	if err != nil {
		fail(w, http.StatusConflict, fmt.Sprintf("no %s/%s in state %v to make %s", kind, name, from, state))
		return
	}
	switch {
	case approve: // and the approval row closes in the same transaction
		if _, err = tx.Exec(ctx, `update town.defs set state = 'retired' where kind = $1 and name = $2 and state in ('active','paused')`, kind, name); err == nil {
			_, err = tx.Exec(ctx, `update town.defs set state = 'active', live = live || jsonb_build_object('approved_at', now())
				where kind = $1 and name = $2 and version = $3`, kind, name, d.Version)
		}
		if err == nil {
			_, err = tx.Exec(ctx, `update town.inbox set state = 'replied', reply = 'approved', replied_by = 'overseer', replied_at = now()
				where wait_key = $1 and state = 'open'`, fmt.Sprintf("def:%s/%s@%d", kind, name, d.Version))
		}
	case state == "rejected":
		if _, err = tx.Exec(ctx, `update town.defs set state = 'rejected' where kind = $1 and name = $2 and version = $3`, kind, name, d.Version); err == nil {
			err = withdrawApprovals(ctx, tx, kind, name)
		}
	default:
		_, err = tx.Exec(ctx, `update town.defs set state = $4 where kind = $1 and name = $2 and version = $3`, kind, name, d.Version, state)
	}
	if err == nil && kind == town.WatchKind && state == "active" {
		// approved or resumed: it starts with a clean record, so an old backoff does not hold it
		_, err = tx.Exec(ctx, `update town.defs set live = live - 'failures' - 'delay_s' - 'until' where kind = 'watch' and name = $1 and state = 'active'`, name)
	}
	if err == nil && kind == town.WatchKind {
		err = goneWithoutRuns(ctx, tx, name)
	}
	if err == nil {
		err = tx.Commit(ctx)
	}
	if err != nil {
		fail(w, http.StatusInternalServerError, err.Error())
		return
	}
	d.State = state
	if (kind == town.WatchKind || kind == town.JobKind) && (state == "active" || state == "paused") {
		if kind == town.WatchKind {
			if err := s.mirror(d); err != nil && s.Log != nil {
				s.Log.Warn("watch mirror", "name", name, "err", err) // the database is the truth; the mirror is for reading
			}
		}
		if s.Core != nil {
			if err := s.Core.SyncSchedules(ctx); err != nil {
				fail(w, http.StatusInternalServerError, "the "+kind+" is "+state+" but its schedule did not follow: "+err.Error()+" (it is retried at the core's start)")
				return
			}
		}
	}
	s.reply(w, r, http.StatusOK, d)
}

// goneWithoutRuns: a watch with no active version (paused, or none approved) runs no more, so no
// run will drop the keys it printed: its finding Threads are gone now, its own standing Thread stays.
// When it runs again, a key it still prints makes its Thread live again, as any key that comes back.
func goneWithoutRuns(ctx context.Context, tx pgx.Tx, name string) error {
	_, err := tx.Exec(ctx, `with stopped as (select not exists (select 1 from town.defs where kind = 'watch' and name = $1
		and state = 'active') as yes)
		update town.threads set gone_at = now() where watch = $1 and not standing and gone_at is null and (select yes from stopped)`, name)
	return err
}

// withdrawApprovals withdraws the open approval rows of a definition's versions.
func withdrawApprovals(ctx context.Context, tx pgx.Tx, kind, name string) error {
	_, err := tx.Exec(ctx, `update town.inbox set state = 'withdrawn' where kind = 'approval' and state = 'open'
		and subject like $1`, fmt.Sprintf("def:%s/%s@%%", kind, name))
	return err
}

// defTrial starts a trial of the newest proposed version, or waits for one already started
// ({"tick": "<id>"}), up to wait seconds (start-then-poll).
func (s *Server) defTrial(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Tick string `json:"tick"`
		Wait int    `json:"wait"`
	}
	_ = json.NewDecoder(r.Body).Decode(&in)
	kind, name := r.PathValue("kind"), r.PathValue("name")
	if kind != town.WatchKind {
		fail(w, http.StatusBadRequest, "only a watch has a trial")
		return
	}
	ctx := r.Context()
	if in.Tick == "" {
		if s.stopSetting(ctx) != nil { // its script's calls would be refused
			fail(w, http.StatusConflict, "the town is stopped (pw start)")
			return
		}
		var v int
		if err := s.Pool.QueryRow(ctx, `select version from town.defs where kind = 'watch' and name = $1 and state = 'proposed'
			order by version desc limit 1`, name).Scan(&v); err != nil {
			fail(w, http.StatusConflict, "no proposed version of "+name+" (pw watch propose <file>)")
			return
		}
		id, err := s.Core.StartWatch(flow.WatchTickIn{Name: name, Kind: "trial", Version: v})
		if err != nil {
			fail(w, http.StatusInternalServerError, err.Error())
			return
		}
		in.Tick = id
	}
	done, err := s.Core.AwaitWatch(in.Tick, time.Duration(min(max(in.Wait, 0), 25))*time.Second)
	if err != nil {
		fail(w, http.StatusNotFound, err.Error())
		return
	}
	d, err := scanDef(s.Pool.QueryRow(ctx, `select `+defCols+` from town.defs d where kind = 'watch' and name = $1 order by version desc limit 1`, name))
	if err != nil {
		fail(w, http.StatusNotFound, "no such watch")
		return
	}
	s.reply(w, r, http.StatusOK, map[string]any{"tick": in.Tick, "done": done, "def": d})
}

// mirror writes the live body to <town>/watches/<name>.py for reading and backup.
func (s *Server) mirror(d Def) error {
	dir := filepath.Join(s.Dir, "watches")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	tmp := filepath.Join(dir, "."+d.Name+".tmp")
	if err := os.WriteFile(tmp, []byte(d.Body), 0o644); err != nil {
		return err
	}
	return os.Rename(tmp, filepath.Join(dir, d.Name+".py"))
}

// taskClaim gives a runner a task's token, once: the core keeps only its hash and the token is
// never in a workflow input. A second claim (a run recovered after a crash) is refused.
func (s *Server) taskClaim(w http.ResponseWriter, r *http.Request) {
	tok := NewToken("pwt_")
	var kind string
	// A watch run claims once; a step recovered after a runner crash claims again, and the
	// new token replaces the old one. A step's expiry counts from its first
	// claim, not from its enqueue: one that waited long for a runner is still claimed.
	err := s.Pool.QueryRow(r.Context(), `update town.tasks set token_hash = $2, expires_at = case
		when token_hash = '' and kind = 'step' then now() + (expires_at - started_at)
		when kind = 'step' then greatest(expires_at, now() + interval '1 hour') else expires_at end
		where id = $1 and (token_hash = '' or kind = 'step') and state = 'running'
		and (expires_at > now() or token_hash = '' and kind = 'step') returning kind`, r.PathValue("id"), HashToken(tok)).Scan(&kind)
	if err != nil {
		fail(w, http.StatusConflict, "no unclaimed running task "+r.PathValue("id"))
		return
	}
	s.reply(w, r, http.StatusOK, map[string]string{"token": tok, "kind": kind})
}
