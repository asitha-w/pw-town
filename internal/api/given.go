package api

import (
	"encoding/json"
	"net/http"
	"regexp"
	"strconv"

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

// masked is a prompt as the page and pw work given show it, with anything shaped like a token replaced: no secret goes into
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
	if json.Unmarshal(b, &in) != nil || in.Task == "" {
		return nil
	}
	g := &client.Given{Task: in.Task, Kind: in.Kind, Profile: in.Profile, Model: in.Settings.Model, MaxTurns: in.Settings.MaxTurns,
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

// givens reads the recorded inputs of the agent workflows among ids, in one call.
func (s *Server) givens(ids []string) (map[string]*client.Given, error) {
	out := map[string]*client.Given{}
	if len(ids) == 0 || s.Core == nil || s.Core.F == nil {
		return out, nil
	}
	ws, err := dbos.ListWorkflows(s.Core.F.Ctx, dbos.WithFilterWorkflowIDs(ids...), dbos.WithFilterName(flow.WfAgent), dbos.WithFilterLoadOutput(false))
	for _, w := range ws {
		if g := givenOf(w); g != nil {
			out[w.ID] = g
		}
	}
	return out, err
}

// taskGiven is GET /v1/tasks/{id}/given: what one agent run was given (pw work given).
func (s *Server) taskGiven(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	gs, err := s.givens([]string{id})
	if err != nil {
		fail(w, http.StatusInternalServerError, err.Error())
		return
	}
	g := gs[id]
	if g == nil {
		fail(w, http.StatusNotFound, "DBOS holds no agent run "+id+": it may be older than limits.history_days ("+
			strconv.Itoa(s.keptDays())+" days), when upkeep deletes it")
		return
	}
	s.reply(w, r, http.StatusOK, g)
}

// keptDays is limits.history_days as the town applies it.
func (s *Server) keptDays() int {
	var l town.Limits
	if s.Town != nil {
		l = s.Town.Limits
	}
	return int(l.History().Hours() / 24)
}
