package api

// The core's side of a step: the worker's or Mayor's result, the runner's progress, usage
// and transcript. Ported in part from v1 core/internal/api/work.go finishWork.

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"slices"

	"github.com/dbos-inc/dbos-transact-golang/dbos"
	"github.com/jackc/pgx/v5"

	"github.com/asitha-w/pw-town/internal/flow"
	"github.com/asitha-w/pw-town/internal/know"
	"github.com/asitha-w/pw-town/internal/plan"
)

// result is POST /v1/tasks/self/result (a step's task token): the body is the worker's result
// or the Mayor's plan or verdict. It is checked; then, in one transaction, the task is done (its token stops working) and the outcome is sent to the agent workflow.
func (s *Server) result(w http.ResponseWriter, r *http.Request) {
	p, ctx := Who(r), r.Context()
	if p.Kind != "step" {
		fail(w, http.StatusForbidden, "only a step submits a result")
		return
	}
	raw, err := io.ReadAll(io.LimitReader(r.Body, 1<<20))
	if err != nil {
		fail(w, http.StatusBadRequest, err.Error())
		return
	}
	var inv, profile string
	if err := s.Pool.QueryRow(ctx, `select coalesce(investigation, ''), coalesce(profile, '') from town.tasks where id = $1`, p.Task).Scan(&inv, &profile); err != nil {
		fail(w, http.StatusInternalServerError, err.Error())
		return
	}
	// A worker cites the calls of its step's attempt (a continuation those of the runs before its
	// park too); the Mayor cites any call of the investigation.
	q, arg := `select c.labels->>'call' from town.record c join town.tasks t on t.id = c.run join town.tasks me on me.id = $1
		where c.kind = 'call' and t.investigation = me.investigation and t.step = me.step and t.attempt = me.attempt`, p.Task
	if profile == "mayor" {
		q, arg = `select c.labels->>'call' from town.record c where c.kind = 'call' and (left(c.run, length($1) + 1) = $1 || '.'
			or c.run in (select id from town.tasks where investigation = $1))`, inv
	}
	cited := plan.Cited{Calls: map[string]bool{}, Node: func(id string) bool {
		var ok bool
		s.Pool.QueryRow(ctx, `select exists (select 1 from knowledge.nodes where id = $1)`, id).Scan(&ok)
		return ok
	}}
	rows, err := s.Pool.Query(ctx, q, arg)
	if err != nil {
		fail(w, http.StatusInternalServerError, err.Error())
		return
	}
	ids, _ := pgx.CollectRows(rows, pgx.RowTo[string])
	for _, id := range ids {
		cited.Calls[id] = true
	}
	if profile == "theme" {
		_, err = flow.CheckThemes(raw)
	} else if profile == "mayor" {
		var t *plan.Turn
		if t, err = plan.CheckTurn(raw, s.Town, cited); err == nil {
			err = s.checkTurn(ctx, inv, t)
		}
		if err == nil && t.Learn != nil && t.Learn.None == "" {
			err = know.CheckLearned(ctx, s.Pool, flow.Learned(t.Learn))
		}
	} else {
		_, err = plan.CheckResult(raw, cited)
	}
	if err != nil {
		fail(w, http.StatusBadRequest, "result refused: "+err.Error()+"; fix it and run pw result again")
		return
	}
	err = pgx.BeginFunc(ctx, s.Pool, func(tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, `update town.tasks set state = 'done', result = $2, ended_at = now() where id = $1 and state = 'running'`, p.Task, raw)
		if err != nil {
			return err
		}
		if tag.RowsAffected() == 0 {
			return errTaskEnded
		}
		return dbos.Send(s.dbosCtx(), p.Task, flow.StepOut{Outcome: "result", Result: raw}, flow.MsgOutcome,
			dbos.WithSendTransaction(tx), dbos.WithIdempotencyKey(p.Task+":result"))
	})
	if errors.Is(err, errTaskEnded) {
		fail(w, http.StatusConflict, "this task has ended")
		return
	}
	if err != nil {
		fail(w, http.StatusInternalServerError, err.Error())
		return
	}
	if s.Core.Hook != nil {
		s.Core.Hook("result-committed")
	}
	s.reply(w, r, http.StatusOK, map[string]string{"task": p.Task, "state": "done"})
}

var errTaskEnded = errors.New("task ended")

// checkTurn checks a judge's verdict against the investigation: its replies and its ask for go to
// parked steps, its new steps fit the plan so far, so the Mayor fixes them in the same turn instead
// of losing a round to a refusal.
func (s *Server) checkTurn(ctx context.Context, inv string, t *plan.Turn) error {
	ids := []string{t.For}
	for id := range t.Replies {
		ids = append(ids, id)
	}
	for _, id := range ids {
		var ok bool
		s.Pool.QueryRow(ctx, `select exists (select 1 from town.tasks where investigation = $1 and step = $2 and state = 'parked')`, inv, id).Scan(&ok)
		if id != "" && !ok {
			return fmt.Errorf("step %s is not parked: reply only to the parked workers your prompt lists", id)
		}
	}
	if t.Verdict != "more" || len(t.Steps) == 0 {
		return nil
	}
	return s.checkMore(ctx, inv, t.Steps)
}

// checkMore validates a judge's new steps against the plan so far.
func (s *Server) checkMore(ctx context.Context, inv string, steps []plan.Step) error {
	var body []byte
	if err := s.Pool.QueryRow(ctx, `select body from town.plans where investigation = $1 order by version desc limit 1`, inv).Scan(&body); err != nil {
		return nil // no plan stored: the workflow checks them when it adds them
	}
	var d plan.Doc
	if err := json.Unmarshal(body, &d); err != nil {
		return nil
	}
	return d.Add(slices.Clone(steps), s.Town)
}

// taskProgress is POST /v1/tasks/{id}/progress (runner): {turns, cost_usd, last, at}, shown in the
// page's agent lane; {} when nothing changed. The answer is the task's state: a runner whose
// task has failed (pw stop cancelled it) kills its run.
func (s *Server) taskProgress(w http.ResponseWriter, r *http.Request) {
	var in map[string]any
	if json.NewDecoder(io.LimitReader(r.Body, 4096)).Decode(&in) != nil {
		fail(w, http.StatusBadRequest, "body: {\"turns\", \"cost_usd\", \"last\", \"at\"}")
		return
	}
	ctx, id := r.Context(), r.PathValue("id")
	if len(in) > 0 {
		b, _ := json.Marshal(in)
		if _, err := s.Pool.Exec(ctx, `update town.tasks set progress = $2 where id = $1 and state in ('running', 'parked')`, id, b); err != nil {
			fail(w, http.StatusInternalServerError, err.Error())
			return
		}
	}
	var st struct {
		State  string `json:"state"`
		Reason string `json:"fail_reason,omitempty"`
	}
	if err := s.Pool.QueryRow(ctx, `select state, coalesce(fail_reason, '') from town.tasks where id = $1`, id).Scan(&st.State, &st.Reason); err != nil {
		fail(w, http.StatusNotFound, "no task "+id)
		return
	}
	s.reply(w, r, http.StatusOK, st)
}

// Usage is what the runner reads from claude's last result line.
type Usage struct {
	Model     string  `json:"model"`
	CostUSD   float64 `json:"cost_usd"`
	TokensIn  int64   `json:"tokens_in"`
	TokensOut int64   `json:"tokens_out"`
	// Tools is how many times the run called each tool (Bash, Read, an MCP tool, ...): kept on its
	// task (progress.tools) until its agent record takes it as measures.
	Tools map[string]int `json:"tools,omitempty"`
}

var toolName = regexp.MustCompile(`^[A-Za-z0-9_.:-]{1,64}$`)

// taskUsage is POST /v1/tasks/{id}/usage (runner): one cost record per run, idempotent per task.
func (s *Server) taskUsage(w http.ResponseWriter, r *http.Request) {
	var u Usage
	if json.NewDecoder(io.LimitReader(r.Body, 16<<10)).Decode(&u) != nil || u.CostUSD < 0 || len(u.Tools) > 64 {
		fail(w, http.StatusBadRequest, "body: {\"model\", \"cost_usd\", \"tokens_in\", \"tokens_out\"}")
		return
	}
	_, err := s.Pool.Exec(r.Context(), `insert into town.record (kind, name, work, run, labels, measures)
		select $6, case when t.profile = 'mayor' then 'mayor' else 'worker' end, i.thread_id, t.id,
		jsonb_strip_nulls(jsonb_build_object('model', $2::text, 'investigation', t.investigation, 'watch', tp.watch)),
		jsonb_build_object('cost_usd', $3::float8, 'tokens_in', $4::bigint, 'tokens_out', $5::bigint)
		from town.tasks t left join town.investigations i on i.id = t.investigation left join town.threads tp on tp.id = i.thread_id
		where t.id = $1 and not exists (select 1 from town.record where kind = $6 and run = $1)`, r.PathValue("id"), u.Model, u.CostUSD, u.TokensIn, u.TokensOut, flow.RecordCost)
	for k, n := range u.Tools { // names and counts only
		if !toolName.MatchString(k) || n < 0 {
			delete(u.Tools, k)
		}
	}
	if err == nil && len(u.Tools) > 0 {
		tj, _ := json.Marshal(u.Tools)
		_, err = s.Pool.Exec(r.Context(), `update town.tasks set progress = coalesce(progress, '{}') || jsonb_build_object('tools', $2::jsonb) where id = $1`, r.PathValue("id"), tj)
	}
	if err != nil {
		fail(w, http.StatusInternalServerError, err.Error())
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

var taskIDRe = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,120}$`)

func (s *Server) transcriptPath(id, file string) (string, error) {
	if !taskIDRe.MatchString(id) || (file != "stream" && file != "stderr") {
		return "", fmt.Errorf("bad task id or file (stream | stderr)")
	}
	return filepath.Join(s.Dir, ".pw", "state", "tasks", id, file+".gz"), nil
}

// taskTranscript is PUT /v1/tasks/{id}/transcript?file=stream|stderr (runner): the gzipped file,
// kept under .pw/state/tasks/<task id>/.
func (s *Server) taskTranscript(w http.ResponseWriter, r *http.Request) {
	path, err := s.transcriptPath(r.PathValue("id"), r.URL.Query().Get("file"))
	if err != nil {
		fail(w, http.StatusBadRequest, err.Error())
		return
	}
	var known bool
	s.Pool.QueryRow(r.Context(), `select exists (select 1 from town.tasks where id = $1)`, r.PathValue("id")).Scan(&known)
	if !known {
		fail(w, http.StatusNotFound, "no task "+r.PathValue("id"))
		return
	}
	body, err := io.ReadAll(io.LimitReader(r.Body, 25<<20))
	if err == nil {
		_, err = gzip.NewReader(bytes.NewReader(body))
	}
	if err != nil {
		fail(w, http.StatusBadRequest, "body: a gzip stream: "+err.Error())
		return
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err == nil {
		err = os.WriteFile(path, body, 0o600)
	}
	if err != nil {
		fail(w, http.StatusInternalServerError, err.Error())
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// taskTranscriptGet is GET /v1/tasks/{id}/transcript?file=stream|stderr: the file, unzipped.
func (s *Server) taskTranscriptGet(w http.ResponseWriter, r *http.Request) {
	file := r.URL.Query().Get("file")
	if file == "" {
		file = "stream"
	}
	path, err := s.transcriptPath(r.PathValue("id"), file)
	if err != nil {
		fail(w, http.StatusBadRequest, err.Error())
		return
	}
	f, err := os.Open(path)
	if err != nil {
		fail(w, http.StatusNotFound, "no transcript for "+r.PathValue("id"))
		return
	}
	defer f.Close()
	zr, err := gzip.NewReader(f)
	if err != nil {
		fail(w, http.StatusInternalServerError, err.Error())
		return
	}
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	io.Copy(w, zr)
}
