package api

// The core's side of a run: its claim, the worker's or Mayor's result or a worker's question, the
// runner's progress, usage and transcript. A run is an agent or script workflow; a Work's row shows
// its runs while they run (town.work.progress), and a result or a question marks the run done there,
// so a second one is refused.

import (
	"bytes"
	"cmp"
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
	"strings"
	"sync"

	"github.com/dbos-inc/dbos-transact-golang/dbos"
	"github.com/jackc/pgx/v5"

	"github.com/asitha-w/pw-town/internal/api/client"
	"github.com/asitha-w/pw-town/internal/flow"
	"github.com/asitha-w/pw-town/internal/know"
	"github.com/asitha-w/pw-town/internal/plan"
)

// Parked is what pw question prints: the worker must stop.
const Parked = "Recorded. Stop now. Do not call pw result. This step will be restarted with the reply."

// Waits is what pw wait prints: the citizen must stop.
const Waits = "Recorded. Stop now. A fresh agent goes on from the ledger when it has happened."

var (
	errRunEnded = errors.New("this run has ended")
	errTooMany  = errors.New("too many questions")
)

// isRun says whether DBOS holds an agent or script workflow of that id.
func (s *Server) isRun(id string) bool {
	ws, err := dbos.ListWorkflows(s.Core.F.Ctx, dbos.WithFilterWorkflowIDs(id), dbos.WithFilterLoadInput(false), dbos.WithFilterLoadOutput(false))
	return err == nil && len(ws) == 1 && (ws[0].Name == flow.WfAgent || ws[0].Name == flow.WfScript)
}

// runClaim is POST /v1/runs/{id}/claim (runner): the run's token, while DBOS has it pending, to
// the executor DBOS gave the run (the body names it), once per attempt (a run recovered after a
// crash is a new attempt). The runner token is shared, so naming the executor proves little; once
// is the lock: the executor claims as it starts the run, and anyone asking after it gets nothing.
// claims lives in the core's memory: after the core restarts, a run's next claim is its first.
func (s *Server) runClaim(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	var in struct {
		Executor string `json:"executor"`
	}
	json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<10)).Decode(&in)
	ws, err := dbos.ListWorkflows(s.Core.F.Ctx, dbos.WithFilterWorkflowIDs(id), dbos.WithFilterStatus(dbos.WorkflowStatusPending),
		dbos.WithFilterLoadInput(false), dbos.WithFilterLoadOutput(false))
	p, ok := s.runPrincipal(r.Context(), s.runToken(id))
	switch {
	case !ok || err != nil || len(ws) != 1:
		fail(w, http.StatusConflict, "no running run "+id)
	case ws[0].ExecutorID != in.Executor:
		fail(w, http.StatusConflict, "run "+id+" was not given to executor "+in.Executor+": claim only the runs you started")
	case !s.claims.first(id, ws[0].Attempts):
		fail(w, http.StatusConflict, "run "+id+" was claimed already in this attempt")
	default:
		s.reply(w, r, http.StatusOK, map[string]string{"token": s.runToken(id), "kind": p.Kind})
	}
}

// claims is the attempt of each run whose token was claimed.
type claims struct {
	mu sync.Mutex
	at map[string]int
}

// first records a claim of run in attempt and reports whether it is the first in that attempt.
func (c *claims) first(run string, attempt int) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	if prev, ok := c.at[run]; ok && prev >= attempt {
		return false
	} else if c.at == nil {
		c.at = map[string]int{}
	}
	c.at[run] = attempt
	return true
}

// ended marks a Work's run done on its row and sends its outcome to its agent workflow, in one
// transaction; errRunEnded when it was done already. more runs first in the transaction.
func (s *Server) ended(ctx context.Context, run, work string, out flow.StepOut, more func(pgx.Tx) error) error {
	return pgx.BeginFunc(ctx, s.Pool, func(tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, `update town.work set progress = jsonb_set(progress, array[$2], progress->$2 || '{"done": true}')
			where id = $1 and progress ? $2 and not coalesce((progress->$2->>'done')::bool, false)`, work, run)
		if err != nil {
			return err
		}
		if tag.RowsAffected() == 0 {
			return errRunEnded
		}
		if more != nil {
			if err := more(tx); err != nil {
				return err
			}
		}
		return dbos.Send(s.dbosCtx(), run, out, flow.MsgOutcome, dbos.WithSendTransaction(tx), dbos.WithIdempotencyKey(run+":"+out.Outcome))
	})
}

// result is POST /v1/runs/self/result (a run's token): the worker's result or the Mayor's plan or
// verdict. It is checked, then the run is done and the outcome sent to its agent workflow.
func (s *Server) result(w http.ResponseWriter, r *http.Request) {
	p, ctx := Who(r), r.Context()
	if p.Kind != "worker" && p.Kind != "mayor" && p.Kind != "citizen" {
		fail(w, http.StatusForbidden, "only a worker, a citizen or the Mayor submits a result")
		return
	}
	raw, err := io.ReadAll(io.LimitReader(r.Body, 1<<20))
	if err != nil {
		fail(w, http.StatusBadRequest, err.Error())
		return
	}
	// A worker cites the calls of its step's attempt (a continuation those of the runs before its
	// park too); the Mayor cites any call of the Work.
	base, _, _ := strings.Cut(strings.TrimPrefix(p.Run, p.Work+"."), ".c")
	q, args := `select labels->>'call' from town.record where kind = 'call' and work = $1 and (run = $2 or run like $2 || '.c%')`, []any{p.Work, p.Work + "." + base}
	if p.Kind == "mayor" {
		q, args = `select labels->>'call' from town.record where kind = 'call' and work = $1`, []any{p.Work}
	}
	cited := plan.Cited{Calls: map[string]bool{}, Node: func(id string) bool {
		var ok bool
		s.Pool.QueryRow(ctx, `select exists (select 1 from knowledge.nodes where id = $1)`, id).Scan(&ok)
		return ok
	}}
	rows, err := s.Pool.Query(ctx, q, args...)
	if err != nil {
		fail(w, http.StatusInternalServerError, err.Error())
		return
	}
	ids, _ := pgx.CollectRows(rows, pgx.RowTo[string])
	for _, id := range ids {
		cited.Calls[id] = true
	}
	if p.Kind == "mayor" {
		var t *plan.Turn
		if t, err = plan.CheckTurn(raw, s.Town, cited); err == nil {
			err = s.checkMore(ctx, p.Work, t)
		}
		if err == nil && t.Learn != nil && t.Learn.None == "" {
			err = know.CheckLearned(ctx, s.Pool, flow.Learned(t.Learn, ""))
		}
	} else if res, cerr := plan.CheckResult(raw, cited); cerr != nil {
		err = cerr
	} else if pr := res.PullRequest; pr != nil { // the record, not the worker, says it opened it
		err = s.opened(ctx, p, args[1].(string), *pr)
	}
	if err != nil {
		fail(w, http.StatusBadRequest, "result refused: "+err.Error()+"; fix it and run pw result again")
		return
	}
	err = s.ended(ctx, p.Run, p.Work, flow.StepOut{Outcome: "result", Result: raw}, nil)
	switch {
	case errors.Is(err, errRunEnded):
		fail(w, http.StatusConflict, err.Error())
	case err != nil:
		fail(w, http.StatusInternalServerError, err.Error())
	default:
		if s.Core.Hook != nil {
			s.Core.Hook("result-committed")
		}
		s.reply(w, r, http.StatusOK, map[string]string{"run": p.Run, "state": "done"})
	}
}

// opened says whether a change of this step (base: its runs; a citizen's: all its wakes) printed
// the pull request's URL. A citizen's names no after_merge: it waits for the merge itself.
func (s *Server) opened(ctx context.Context, p client.Principal, base string, pr plan.PullRequest) error {
	if p.Kind == "citizen" && pr.AfterMerge != "" {
		return errors.New("pull_request: a citizen names no after_merge; wait for the merge (pw wait --pull-request) and go on yourself")
	}
	var made bool
	s.Pool.QueryRow(ctx, `select exists (select 1 from town.record where kind = 'call' and work = $1
		and (run = $2 or run like $2 || '.c%') and labels->>'change' = 'yes' and body->>'stdout' like '%' || $3 || '%')`,
		p.Work, base, pr.URL()).Scan(&made)
	if !made {
		return fmt.Errorf("pull_request: no change of this Work's agent printed %s; name the pull request your own gh pr create opened", pr.URL())
	}
	return nil
}

// wait is POST /v1/runs/self/wait (a citizen's token), body {pull_request, gone, after, notes}: the
// run ends parked and its Work waits for a pull request it opened to merge or close, for its
// finding to go (a watch's Work; after bounds it), or for a time; then a fresh agent goes on.
func (s *Server) wait(w http.ResponseWriter, r *http.Request) {
	p, ctx := Who(r), r.Context()
	var in struct {
		flow.WaitFor
		Notes string `json:"notes"`
	}
	if p.Kind != "citizen" {
		fail(w, http.StatusForbidden, "only a citizen waits with pw wait")
		return
	}
	if json.NewDecoder(io.LimitReader(r.Body, 1<<16)).Decode(&in) != nil || strings.TrimSpace(in.Notes) == "" || len(in.Notes) > 4000 {
		fail(w, http.StatusBadRequest, `body: {"pull_request": {"repo", "number"} | "gone": true | "after": "30m", "notes": 1-4000 chars (what you have established)}`)
		return
	}
	var err error
	switch n := map[bool]int{true: 1}[in.PullRequest != nil] + map[bool]int{true: 1}[in.Gone] + map[bool]int{true: 1}[in.After != "" && !in.Gone]; {
	case n != 1:
		err = errors.New("wait for one thing: --pull-request, --gone (with --after as its bound) or --after")
	case in.PullRequest != nil:
		err = s.opened(ctx, p, p.Work+".citizen", *in.PullRequest)
	case in.Gone:
		var watch string
		s.Pool.QueryRow(ctx, `select coalesce(watch, '') from town.work where id = $1`, p.Work).Scan(&watch)
		if watch == "" {
			err = errors.New("--gone: only a watch's Work has a finding to go")
		}
	}
	if err == nil && in.After != "" {
		_, err = plan.LaterAfter(in.After)
	}
	if err != nil {
		fail(w, http.StatusBadRequest, "wait refused: "+err.Error())
		return
	}
	switch err := s.ended(ctx, p.Run, p.Work, flow.StepOut{Outcome: "parked", Notes: in.Notes, Wait: &in.WaitFor}, nil); {
	case errors.Is(err, errRunEnded):
		fail(w, http.StatusConflict, err.Error())
	case err != nil:
		fail(w, http.StatusInternalServerError, err.Error())
	default:
		s.reply(w, r, http.StatusOK, map[string]string{"run": p.Run, "state": "parked", "say": Waits})
	}
}

// checkMore checks a judge's new steps against the Work's plan so far, so the Mayor fixes them in
// the same turn instead of losing a round to a refusal.
func (s *Server) checkMore(ctx context.Context, work string, t *plan.Turn) error {
	if t.Verdict != "more" || len(t.Steps) == 0 {
		return nil
	}
	var body []byte
	if s.Pool.QueryRow(ctx, `select state->'plan' from town.work where id = $1`, work).Scan(&body) != nil {
		return nil // no plan kept: the workflow checks them when it adds them
	}
	var d plan.Doc
	if json.Unmarshal(body, &d) != nil {
		return nil
	}
	return d.Add(slices.Clone(t.Steps), s.Town)
}

// question is POST /v1/runs/self/question (a worker's token), body {text, notes, options, leave}:
// the run ends parked, and the Work asks the overseer; the step runs again with the reply. leave
// is the id of a change of this Work the broker refused for its level: the Work asks the overseer
// leave for exactly that command (options yes, no). Every question of a step counts, across its
// continuations (town.work.state.asked).
func (s *Server) question(w http.ResponseWriter, r *http.Request) {
	p, ctx := Who(r), r.Context()
	var in struct {
		Text    string   `json:"text"`
		Notes   string   `json:"notes"`
		Options []string `json:"options"`
		Leave   string   `json:"leave"`
	}
	if json.NewDecoder(r.Body).Decode(&in) != nil || strings.TrimSpace(in.Text) == "" || len(in.Text) > 1000 ||
		strings.TrimSpace(in.Notes) == "" || len(in.Notes) > 4000 || len(in.Options) > 8 {
		fail(w, http.StatusBadRequest, `body: {"text": 1-1000 chars, "notes": 1-4000 chars (what you have established), "options": at most 8}`)
		return
	}
	if p.Kind != "worker" && p.Kind != "citizen" {
		fail(w, http.StatusForbidden, "only a worker or a citizen asks with pw question; the Mayor asks with pw result --verdict ask")
		return
	}
	if in.Leave != "" {
		var ok bool
		s.Pool.QueryRow(ctx, `select exists (select 1 from town.record where kind = $1 and labels->>'call' = $2 and work = $3
			and labels->>'refused' = 'yes' and labels->>'needs' in ('propose', 'finish'))`, flow.RecordCall, in.Leave, p.Work).Scan(&ok)
		if !ok {
			fail(w, http.StatusBadRequest, "--leave takes the id of a change of this Work the broker refused for its level (its rule says so)")
			return
		}
		in.Options = nil
	}
	max := s.Town.HITL.MaxQuestionsPerStep
	err := s.ended(ctx, p.Run, p.Work, flow.StepOut{Outcome: "parked", Question: in.Text, Notes: in.Notes, Options: in.Options, Leave: in.Leave}, func(tx pgx.Tx) error {
		var asked int
		if err := tx.QueryRow(ctx, `update town.work set state = jsonb_set(state, '{asked}', coalesce(state->'asked', '{}') ||
			jsonb_build_object($2::text, coalesce((state->'asked'->>$2)::int, 0) + 1)) where id = $1
			returning (state->'asked'->>$2)::int`, p.Work, p.Step).Scan(&asked); err != nil {
			return err
		}
		if asked > max {
			return errTooMany
		}
		return nil
	})
	switch {
	case errors.Is(err, errTooMany):
		fail(w, http.StatusTooManyRequests, fmt.Sprintf("this step has asked %d questions: answer with what you have (pw result)", max))
	case errors.Is(err, errRunEnded):
		fail(w, http.StatusConflict, err.Error())
	case err != nil:
		fail(w, http.StatusInternalServerError, err.Error())
	default:
		s.reply(w, r, http.StatusOK, map[string]string{"run": p.Run, "state": "parked", "say": Parked})
	}
}

// runProgress is POST /v1/runs/{id}/progress (runner): {turns, cost_usd, last, at}, kept on its
// Work's row; {} when nothing changed. The answer is the run's state: a runner whose run is no
// longer pending (pw end or pw stop cancelled it) kills it.
func (s *Server) runProgress(w http.ResponseWriter, r *http.Request) {
	var in map[string]any
	if json.NewDecoder(io.LimitReader(r.Body, 4096)).Decode(&in) != nil {
		fail(w, http.StatusBadRequest, "body: {\"turns\", \"cost_usd\", \"last\", \"at\"}")
		return
	}
	ctx, id := r.Context(), r.PathValue("id")
	st := map[string]string{"state": "running"}
	p, ok := s.runPrincipal(ctx, s.runToken(id))
	if !ok {
		st = map[string]string{"state": "failed", "fail_reason": "cancelled"}
	} else if len(in) > 0 && p.Work != "" {
		b, _ := json.Marshal(in)
		if _, err := s.Pool.Exec(ctx, `update town.work set progress = jsonb_set(progress, array[$2], progress->$2 || $3)
			where id = $1 and progress ? $2`, p.Work, id, b); err != nil {
			fail(w, http.StatusInternalServerError, err.Error())
			return
		}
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
	// Work's row (progress.tools) until its agent record takes it as measures.
	Tools map[string]int `json:"tools,omitempty"`
}

var toolName = regexp.MustCompile(`^[A-Za-z0-9_.:-]{1,64}$`)

// runUsage is POST /v1/runs/{id}/usage (runner): one cost record per run, idempotent, with its
// tool calls (names and counts only) as measures.
func (s *Server) runUsage(w http.ResponseWriter, r *http.Request) {
	var u Usage
	if json.NewDecoder(io.LimitReader(r.Body, 16<<10)).Decode(&u) != nil || u.CostUSD < 0 || len(u.Tools) > 64 {
		fail(w, http.StatusBadRequest, "body: {\"model\", \"cost_usd\", \"tokens_in\", \"tokens_out\"}")
		return
	}
	id := r.PathValue("id")
	p, ok := s.runPrincipal(r.Context(), s.runToken(id))
	if !ok {
		fail(w, http.StatusNotFound, "no running run "+id)
		return
	}
	m := map[string]any{"cost_usd": u.CostUSD, "tokens_in": u.TokensIn, "tokens_out": u.TokensOut}
	for k, n := range u.Tools { // names and counts only
		if toolName.MatchString(k) && n >= 0 {
			m["tool:"+k] = n
		}
	}
	mj, _ := json.Marshal(m)
	var watch *string
	s.Pool.QueryRow(r.Context(), `select watch from town.work where id = $1`, p.Work).Scan(&watch)
	_, err := s.Pool.Exec(r.Context(), `insert into town.record (kind, name, work, run, labels, measures)
		select $5, $6, nullif($2, ''), $1, jsonb_strip_nulls(jsonb_build_object('model', $3::text, 'watch', $4::text)), $7::jsonb
		where not exists (select 1 from town.record where kind = $5 and run = $1)`, id, p.Work, u.Model, watch, flow.RecordCost,
		cmp.Or(map[string]string{"mayor": "mayor", "citizen": "citizen"}[p.Kind], "worker"), mj)
	if err != nil {
		fail(w, http.StatusInternalServerError, err.Error())
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

var runIDRe = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,120}$`)

func (s *Server) transcriptPath(id, file string) (string, error) {
	if !runIDRe.MatchString(id) || (file != "stream" && file != "stderr") {
		return "", fmt.Errorf("bad run id or file (stream | stderr)")
	}
	return filepath.Join(s.Dir, ".pw", "state", "runs", id, file+".gz"), nil
}

// runTranscript is PUT /v1/runs/{id}/transcript?file=stream|stderr (runner): the gzipped file,
// kept under .pw/state/runs/<run's workflow id>/.
func (s *Server) runTranscript(w http.ResponseWriter, r *http.Request) {
	path, err := s.transcriptPath(r.PathValue("id"), r.URL.Query().Get("file"))
	if err != nil {
		fail(w, http.StatusBadRequest, err.Error())
		return
	}
	if !s.isRun(r.PathValue("id")) {
		fail(w, http.StatusNotFound, "no run "+r.PathValue("id"))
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
	if err = os.MkdirAll(filepath.Dir(path), 0o700); err == nil {
		err = os.WriteFile(path, body, 0o600)
	}
	if err != nil {
		fail(w, http.StatusInternalServerError, err.Error())
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// runTranscriptGet is GET /v1/runs/{id}/transcript?file=stream|stderr: the file, unzipped.
func (s *Server) runTranscriptGet(w http.ResponseWriter, r *http.Request) {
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
