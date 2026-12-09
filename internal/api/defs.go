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

	"github.com/asitha-w/pw-town/internal/flow"
	"github.com/asitha-w/pw-town/internal/runes"
	"github.com/asitha-w/pw-town/internal/town"
	"github.com/asitha-w/pw-town/internal/watch"
)

// Def is one version of a definition: proposed by the Mayor, activated only by
// the overseer's approval, versioned by name.
type Def struct {
	ID         string          `json:"id"` // watch-3: one id for all its versions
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
const defCols = `coalesce(town.id_of(kind, name), ''), kind, name, version, body, doc, state, (select jsonb_build_object('run', r.run, 'ok', r.labels->>'outcome' = 'ok',
	'findings', r.measures->'findings', 'output', r.body->'output', 'error', r.body->'error', 'at', r.at) from town.record r where r.kind = 'watch'
	and r.name = d.name and r.labels->>'run' = 'trial' and r.labels->>'version' = d.version::text order by r.id desc limit 1),
	by, at, (live->>'approved_at')::timestamptz`

func scanDef(row pgx.Row) (Def, error) {
	var d Def
	err := row.Scan(&d.ID, &d.Kind, &d.Name, &d.Version, &d.Body, &d.Doc, &d.State, &d.Trial, &d.By, &d.At, &d.ApprovedAt)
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
		ask = fmt.Sprintf("Approve the job %s? Every %s a Work (key job/%s) has a worker of role %s work on this goal:\n%s", j.Name, town.Every(j.Every), j.Name, j.Role, j.Goal)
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
		if _, err := tx.Exec(ctx, `insert into town.defs (kind, name, version, body, doc, state, by)
			values ($1, $2, coalesce((select max(version) from town.defs where kind = $1 and name = $2), 0) + 1, $3, $4, 'proposed', $5)`,
			in.Kind, name, in.Body, doc, Who(r).Caller); err != nil {
			fail(w, http.StatusInternalServerError, err.Error())
			return
		}
	}
	d, err := scanDef(tx.QueryRow(ctx, `select `+defCols+` from town.defs d where kind = $1 and name = $2 order by version desc limit 1`, in.Kind, name))
	if err == nil {
		err = tx.Commit(ctx)
	}
	if err == nil && !same && s.Core != nil { // an older version's proposal is answered no more; a job's is asked now (a watch's after its trial)
		if err = s.Core.Withdraw(in.Kind, name, d.Version); err == nil && ask != "" {
			err = s.Core.Propose(flow.ProposalIn{Kind: d.Kind, Name: d.Name, Version: d.Version, Question: ask})
		}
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

// WatchState is a watch's last tick (its newest watch record), its backoff (live) and its live Works.
type WatchState struct {
	Version    int        `json:"version"`
	LastRun    *string    `json:"last_run"`
	LastRunAt  *time.Time `json:"last_run_at"`
	LastOK     *bool      `json:"last_ok"`
	LastError  *string    `json:"last_error"`
	LastOutput *string    `json:"last_output"`
	Failures   int        `json:"failures"`
	DelayS     int        `json:"delay_s"`
	LiveWorks  int        `json:"live_works"`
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
		Versions []Def       `json:"versions"`
		State    *WatchState `json:"state"`
	}{Versions: ds}
	var st WatchState
	if kind == town.WatchKind && s.Pool.QueryRow(ctx, `select (r.labels->>'version')::int, r.run, r.at, r.labels->>'outcome' = 'ok', r.body->>'error', r.body->>'output',
		coalesce((d.live->>'failures')::int, 0), coalesce((d.live->>'delay_s')::int, 0),
		(select count(*) from town.work where watch = $2)
		from town.record r left join town.defs d on d.kind = 'watch' and d.name = r.name and d.state in ('active', 'paused')
		where r.kind = $1 and r.name = $2 and r.labels->>'run' = 'tick' order by r.at desc, r.id desc limit 1`, flow.RecordWatch, name).Scan(
		&st.Version, &st.LastRun, &st.LastRunAt, &st.LastOK, &st.LastError, &st.LastOutput, &st.Failures, &st.DelayS, &st.LiveWorks) == nil {
		out.State = &st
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
	s.steered(w, r, "approve", controlRun(r.PathValue("kind"), r.PathValue("name")), func(w http.ResponseWriter) string {
		s.setDefState(w, r, r.PathValue("kind"), r.PathValue("name"), in.Version, []string{"proposed"}, "active", true)
		return flow.WfProposal
	})
	if s.Core != nil {
		s.Core.Answer(r.PathValue("kind"), r.PathValue("name"), in.Version, "approve") // its proposal finds it decided
	}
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

func (s *Server) defResume(w http.ResponseWriter, r *http.Request) {
	s.steered(w, r, "resume", controlRun(r.PathValue("kind"), r.PathValue("name")), func(w http.ResponseWriter) string {
		s.setDefState(w, r, r.PathValue("kind"), r.PathValue("name"), 0, []string{"paused"}, "active", false)
		return flow.WfSchedule
	})
}

func (s *Server) defReject(w http.ResponseWriter, r *http.Request) {
	s.steered(w, r, "reject", controlRun(r.PathValue("kind"), r.PathValue("name")), func(w http.ResponseWriter) string {
		s.setDefState(w, r, r.PathValue("kind"), r.PathValue("name"), 0, []string{"proposed"}, "rejected", false)
		return flow.WfProposal
	})
}

var errNoDef = errors.New("no such version in that state")

// setDefState is changeDef answered over HTTP.
func (s *Server) setDefState(w http.ResponseWriter, r *http.Request, kind, name string, version int, from []string, state string, approve bool) {
	d, err := s.changeDef(r.Context(), kind, name, version, from, state, approve)
	switch {
	case errors.Is(err, errNoDef):
		fail(w, http.StatusConflict, fmt.Sprintf("no %s/%s in state %v to make %s", kind, name, from, state))
	case err != nil:
		fail(w, http.StatusInternalServerError, err.Error())
	default:
		s.reply(w, r, http.StatusOK, d)
	}
}

// decide is Core.Decide: a proposal's answer. A version decided already (its activate or reject route
// answered it first) is no error.
func (s *Server) decide(ctx context.Context, kind, name string, version int, approve bool) error {
	state := map[bool]string{true: "active", false: "rejected"}[approve]
	_, err := s.changeDef(ctx, kind, name, version, []string{"proposed"}, state, approve)
	if errors.Is(err, errNoDef) {
		return nil
	}
	return err
}

// changeDef moves a version (0: the newest in one of from) to state. An approval retires the live
// version it replaces; a rejection withdraws the definition's proposals. The mirror in
// <town>/watches follows the live body, and the schedules follow the states.
func (s *Server) changeDef(ctx context.Context, kind, name string, version int, from []string, state string, approve bool) (Def, error) {
	tx, err := s.Pool.Begin(ctx)
	if err != nil {
		return Def{}, err
	}
	defer tx.Rollback(ctx)
	d, err := scanDef(tx.QueryRow(ctx, `select `+defCols+` from town.defs d where kind = $1 and name = $2
		and ($3 = 0 or version = $3) and state = any($4) order by version desc limit 1 for update`, kind, name, version, from))
	if err != nil {
		return d, errNoDef
	}
	switch {
	case approve:
		if _, err = tx.Exec(ctx, `update town.defs set state = 'retired' where kind = $1 and name = $2 and state in ('active','paused')`, kind, name); err == nil {
			_, err = tx.Exec(ctx, `update town.defs set state = 'active', live = live || jsonb_build_object('approved_at', now())
				where kind = $1 and name = $2 and version = $3`, kind, name, d.Version)
		}
	default:
		_, err = tx.Exec(ctx, `update town.defs set state = $4 where kind = $1 and name = $2 and version = $3`, kind, name, d.Version, state)
	}
	if err == nil && kind == town.WatchKind && state == "active" {
		// approved or resumed: it starts with a clean record, so an old backoff does not hold it
		_, err = tx.Exec(ctx, `update town.defs set live = live - 'failures' - 'delay_s' - 'until' where kind = 'watch' and name = $1 and state = 'active'`, name)
	}
	if err == nil {
		err = tx.Commit(ctx)
	}
	if err != nil {
		return d, err
	}
	d.State = state
	if state == "rejected" && s.Core != nil {
		s.Core.Answer(kind, name, d.Version, "reject")
	}
	if (kind == town.WatchKind || kind == town.JobKind) && (state == "active" || state == "paused") {
		if kind == town.WatchKind {
			if err := s.mirror(d); err != nil && s.Log != nil {
				s.Log.Warn("watch mirror", "name", name, "err", err) // the database is the truth; the mirror is for reading
			}
		}
		if s.Core != nil {
			if err := s.Core.SyncSchedules(ctx); err != nil {
				return d, fmt.Errorf("the %s is %s but its schedule did not follow: %w (it is retried at the core's start)", kind, state, err)
			}
		}
	}
	return d, nil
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
			fail(w, http.StatusConflict, "no proposed version of "+name+" (pw define <file>)")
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
