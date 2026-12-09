package api

import (
	"encoding/json"
	"net/http"
	"regexp"
	"strconv"
	"strings"

	"github.com/dbos-inc/dbos-transact-golang/dbos"

	"github.com/asitha-w/pw-town/internal/api/client"
	"github.com/asitha-w/pw-town/internal/flow"
	"github.com/asitha-w/pw-town/internal/town"
)

// What an agent run was given is its agent workflow's recorded input (flow.StepIn), read back from
// DBOS, never rebuilt: a rebuilt prompt can differ from the one that ran. It lives as long as DBOS
// keeps the run (upkeep prunes finished work after limits.history_days).

var (
	givenRole  = regexp.MustCompile(`(?m)^Your role: (\S+) \(version (\d+)\)\. The overseer wrote`)
	givenMayor = regexp.MustCompile(`(?m)^The overseer's instructions for you, the Mayor \(version (\d+)\)\.`)
	givenBook  = regexp.MustCompile(`(?m)^Your step is part of the town's playbook (\S+) \(|^--- playbook ---\n([^\s:]+):`)
	// tokenShape: the town's own tokens, GitHub's, Anthropic's, an AWS key id, a JSON Web Token, a private key block, what follows "Bearer"
	tokenShape = regexp.MustCompile(`\bpw[srt]_[A-Za-z0-9_-]{8,}|\bgh[pousr]_[A-Za-z0-9]{20,}|\bgithub_pat_[A-Za-z0-9_]{20,}|\bsk-ant-[A-Za-z0-9_-]{20,}|\bAKIA[0-9A-Z]{16}\b|\beyJ[A-Za-z0-9_-]{10,}\.[A-Za-z0-9_-]{10,}\.[A-Za-z0-9_-]{10,}|-----BEGIN [A-Z ]*PRIVATE KEY-----[\s\S]*?-----END [A-Z ]*PRIVATE KEY-----|(?i:\bbearer\s+)[A-Za-z0-9._~+/=-]{20,}`)
)

// masked is a prompt as the page and pw show show it, with anything shaped like a token replaced: no secret goes into
// a prompt by design, but it carries earlier steps' results, and a worker that printed a token may have quoted it there.
func masked(s string) string { return tokenShape.ReplaceAllString(s, "[masked: looks like a token]") }

// givenOf maps an agent workflow's recorded input. The role and the playbook are the ones its prompt
// names: a worker's role only when it is the run's profile (a step's profile is its role's name),
// the Mayor's role the last such line (the town's offer ends its brief).
func givenOf(w dbos.WorkflowStatus) *client.Given {
	b, _ := json.Marshal(w.Input)
	if s, ok := w.Input.(string); ok { // DBOS lists a JSON input as its text
		b = []byte(s)
	}
	var in flow.StepIn
	if json.Unmarshal(b, &in) != nil || in.Run == "" {
		return nil
	}
	g := &client.Given{Run: in.Run, Kind: in.Kind, Profile: in.Profile, Model: in.Settings.Model, MaxTurns: in.Settings.MaxTurns,
		MaxUSD: in.Settings.MaxUSD, Uses: in.Uses, Prompt: masked(in.Prompt)}
	if m := givenRole.FindStringSubmatch(in.Prompt); m != nil && m[1] == in.Profile && in.Kind == "worker" {
		g.Role = m[1]
		g.RoleVersion, _ = strconv.Atoi(m[2])
	}
	if ms := givenMayor.FindAllStringSubmatch(in.Prompt, -1); len(ms) > 0 && in.Kind == "mayor" {
		g.Role = "mayor"
		g.RoleVersion, _ = strconv.Atoi(ms[len(ms)-1][1])
	}
	if m := givenBook.FindStringSubmatch(in.Prompt); m != nil {
		g.Playbook = m[1] + m[2]
	}
	return g
}

// runGet is GET /v1/runs/{id}: one agent run (run-12 or its workflow id) as its Work's page shows it
// (what it was given and found, its steps, its cost and its tool calls), with the Work it is a run of.
func (s *Server) runGet(w http.ResponseWriter, r *http.Request) {
	ctx, ref := r.Context(), strings.ToLower(r.PathValue("id"))
	s.Pool.QueryRow(ctx, `select ref from town.enums where set = 'id' and value = $1 and ref is not null`, ref).Scan(&ref)
	d := s.dbosCtx()
	if d == nil {
		fail(w, http.StatusServiceUnavailable, "the core has no DBOS")
		return
	}
	ws, err := dbos.ListWorkflows(d, dbos.WithFilterWorkflowIDs(ref), dbos.WithFilterLoadInput(false), dbos.WithFilterLoadOutput(false))
	if err != nil {
		fail(w, http.StatusInternalServerError, err.Error())
		return
	}
	if len(ws) == 0 {
		fail(w, http.StatusNotFound, "DBOS holds no run "+r.PathValue("id")+": it may be older than limits.history_days ("+
			strconv.Itoa(s.keptDays())+" days), when upkeep deletes it")
		return
	}
	work, _ := ws[0].Attributes["work"].(string)
	if ws[0].Name != flow.WfAgent || work == "" {
		fail(w, http.StatusNotFound, r.PathValue("id")+" is a watch's run, not an agent run of a Work: its watch's runs are on pw show <watch>")
		return
	}
	rs, err := s.runs(ctx, work, nil)
	if err != nil {
		fail(w, http.StatusInternalServerError, err.Error())
		return
	}
	out := client.RunPage{Work: work}
	s.Pool.QueryRow(ctx, `select coalesce(town.id_of('work', $1), $1)`, work).Scan(&out.Work)
	for _, x := range rs {
		if x.Ref == ref {
			out.Run = x
		}
	}
	s.reply(w, r, http.StatusOK, out)
}

// recordGet is GET /v1/records/{id}: one record (record-812), its body masked as a shown prompt is.
func (s *Server) recordGet(w http.ResponseWriter, r *http.Request) {
	var x client.Record
	var body string
	n, ok := strings.CutPrefix(strings.ToLower(r.PathValue("id")), "record-")
	if !ok || s.Pool.QueryRow(r.Context(), `select 'record-' || id, at, kind, name, coalesce(town.id_of('work', work), work, ''),
		coalesce(town.id_of('run', run), run, ''), labels, measures, coalesce(body, 'null')::text from town.record where id::text = $1`, n).Scan(
		&x.ID, &x.At, &x.Kind, &x.Name, &x.Work, &x.Run, &x.Labels, &x.Measures, &body) != nil {
		fail(w, http.StatusNotFound, "no record "+r.PathValue("id"))
		return
	}
	if x.Body = json.RawMessage(masked(body)); !json.Valid(x.Body) {
		x.Body, _ = json.Marshal(masked(body))
	}
	s.reply(w, r, http.StatusOK, x)
}

// keptDays is limits.history_days as the town applies it.
func (s *Server) keptDays() int {
	var l town.Limits
	if s.Town != nil {
		l = s.Town.Limits
	}
	return int(l.History().Hours() / 24)
}
