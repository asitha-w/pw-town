package api

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"slices"
	"strings"

	"github.com/dbos-inc/dbos-transact-golang/dbos"

	"github.com/asitha-w/pw-town/internal/api/client"
	"github.com/asitha-w/pw-town/internal/flow"
	"github.com/asitha-w/pw-town/internal/town"
)

// Callers of the API. Session and Runner hold tokens whose hashes sit in tokens.json; a runner's
// credential (pwc_, runners.go) is a Runner too, named, and reaches only its own routes; a Run token
// belongs to one agent or script run and works while DBOS has that run pending (runToken); Page is
// a tokenless GET that holds the page's key, which only the overseer's link carries (view.Admits);
// no Host name makes one. Anyone marks the one route without auth (/health).
const (
	Session = "session"
	Runner  = "runner"
	Run     = "run"
	Page    = "page"
	Anyone  = "anyone"
)

// all is every caller a request can authenticate as.
var all = []string{Session, Runner, Run, Page}

// Tokens maps a caller (session or runner) to the sha256 (hex) of its token: the core's tokens.json,
// {"session": "<sha256>", "runner": "<sha256>"}.
type Tokens map[string]string

// LoadTokens reads and checks tokens.json.
func LoadTokens(path string) (Tokens, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("tokens: %w", err)
	}
	var t Tokens
	if err := json.Unmarshal(b, &t); err != nil {
		return nil, fmt.Errorf("tokens %s: %w", path, err)
	}
	for caller, h := range t {
		if caller != Session && caller != Runner {
			delete(t, caller) // a caller an older pw wrote
			continue
		}
		if b, err := hex.DecodeString(h); err != nil || len(b) != sha256.Size {
			return nil, fmt.Errorf("tokens %s: %s is not a sha256 in hex", path, caller)
		}
	}
	return t, nil
}

// HashToken is town.HashToken: how tokens.json stores a token.
var HashToken = town.HashToken

// NewToken makes a random token: prefix + 48 hex characters.
func NewToken(prefix string) string {
	b := make([]byte, 24)
	rand.Read(b) // never fails (crypto/rand)
	return prefix + hex.EncodeToString(b)
}

// authenticate maps the bearer token to a principal. The token itself is never logged or kept.
func (s *Server) authenticate(r *http.Request) (client.Principal, bool) {
	tok, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
	if !ok || tok == "" {
		// the page: no token, the page's key in its cookie (view.Admits), a GET from its own origin
		return client.Principal{Caller: Page}, s.View != nil && s.View.Admits(r)
	}
	h := HashToken(tok)
	for _, caller := range []string{Session, Runner} {
		want := s.Tokens[caller]
		if want != "" && subtle.ConstantTimeCompare([]byte(h), []byte(want)) == 1 {
			return client.Principal{Caller: caller}, true
		}
	}
	if strings.HasPrefix(tok, "pwc_") { // a runner's credential (runners.go)
		return s.credentialPrincipal(r.Context(), tok)
	}
	return s.runPrincipal(r.Context(), tok)
}

// A run's token is pwt_<hex of its workflow id>_<hmac>: the HMAC of the workflow id under a key
// derived from tokens.json, which only the core reads. Nothing about it is stored: it is valid
// while DBOS has the run pending (an agent or script workflow), and its scope comes from the run's
// attributes (its Work, step and connections). The runner claims it (POST /v1/runs/{id}/claim)
// with its own token; a claim again (a run recovered after a crash) gets the same token.
func (s *Server) runToken(wf string) string {
	m := hmac.New(sha256.New, []byte("pw-run-token\x00"+s.Tokens[Session]+"\x00"+s.Tokens[Runner]))
	m.Write([]byte(wf))
	return "pwt_" + hex.EncodeToString([]byte(wf)) + "_" + hex.EncodeToString(m.Sum(nil))
}

// runPrincipal checks a run token and reads its run's scope from DBOS.
func (s *Server) runPrincipal(ctx context.Context, tok string) (client.Principal, bool) {
	body, ok := strings.CutPrefix(tok, "pwt_")
	hexID, _, _ := strings.Cut(body, "_")
	id, err := hex.DecodeString(hexID)
	if !ok || err != nil || len(id) == 0 || s.Core == nil || s.Core.F == nil ||
		subtle.ConstantTimeCompare([]byte(tok), []byte(s.runToken(string(id)))) != 1 {
		return client.Principal{}, false
	}
	ws, err := dbos.ListWorkflows(s.Core.F.Ctx, dbos.WithFilterWorkflowIDs(string(id)), dbos.WithFilterStatus(dbos.WorkflowStatusPending),
		dbos.WithFilterLoadInput(false), dbos.WithFilterLoadOutput(false))
	if err != nil || len(ws) != 1 || ws[0].Name != flow.WfAgent && ws[0].Name != flow.WfScript {
		return client.Principal{}, false
	}
	a := ws[0].Attributes
	str := func(k string) string { v, _ := a[k].(string); return v }
	p := client.Principal{Caller: Run, Run: string(id), Kind: "watch", Work: str("work"), Step: str("step")}
	if ws[0].Name == flow.WfAgent {
		p.Kind = map[bool]string{true: "mayor", false: "worker"}[str("step") == "mayor"]
		if strings.HasPrefix(str("step"), "citizen.") { // a citizen's wake (docs/design/citizens.md): a worker to the broker
			p.Kind = "citizen"
		}
	}
	if us, ok := a["uses"].([]any); ok {
		for _, u := range us {
			if v, ok := u.(string); ok {
				p.Uses = append(p.Uses, v)
			}
		}
	}
	return p, true
}

type ctxKey struct{}

// Who is the principal of a request that passed a guard.
func Who(r *http.Request) client.Principal {
	p, _ := r.Context().Value(ctxKey{}).(client.Principal)
	return p
}

// guard wraps h with authentication and the route's callers; the page may only GET, and a watch run's
// token only makes tool calls and reads knowledge.
func (s *Server) guard(callers []string, h http.HandlerFunc) http.HandlerFunc {
	if slices.Contains(callers, Anyone) {
		return h
	}
	return func(w http.ResponseWriter, r *http.Request) {
		p, ok := s.authenticate(r)
		if !ok && p.Caller == unavailable { // not a refusal: a runner keeps its outcome and tries again
			fail(w, http.StatusServiceUnavailable, "the core cannot check the token now")
			return
		}
		if !ok {
			fail(w, http.StatusUnauthorized, "missing, unknown or expired token (set PW_TOKEN)")
			return
		}
		if !slices.Contains(callers, p.Caller) {
			fail(w, http.StatusForbidden, fmt.Sprintf("a %s token cannot do this", p.Caller))
			return
		}
		if p.Caller == Runner && r.URL.Path != "/v1/whoami" && r.URL.Path != "/v1/runners/heartbeat" && (p.Runner != "") != selfRoute(r.URL.Path) {
			fail(w, http.StatusForbidden, map[bool]string{true: "a runner's credential only carries the calls of the connections it holds",
				false: "only a runner's own credential does this"}[p.Runner != ""])
			return
		}
		if p.Caller == Page && r.Method != http.MethodGet {
			fail(w, http.StatusForbidden, "the page only reads")
			return
		}
		// a watch run makes tool calls and reads Town knowledge (GET only: the overseer's word)
		if p.Caller == Run && p.Kind == "watch" && !strings.HasPrefix(r.URL.Path, "/v1/calls") && r.URL.Path != "/v1/whoami" &&
			!(r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/v1/know/")) {
			fail(w, http.StatusForbidden, "a watch run can only make tool calls (pw x) and read knowledge")
			return
		}
		h(w, r.WithContext(context.WithValue(r.Context(), ctxKey{}, p)))
	}
}
