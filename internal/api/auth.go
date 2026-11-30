package api

import (
	"context"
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

	"github.com/asitha-w/pw-town/internal/api/client"
	"github.com/asitha-w/pw-town/internal/town"
	"github.com/asitha-w/pw-town/internal/view"
)

// Roles. Session and Runner are role tokens whose hashes sit in
// tokens.json; Task tokens are minted per task (town.tasks.token_hash); View is a tokenless GET
// from this machine. Overseer has no token: an overseer route takes the Mayor's token and a signed grant,
// and the signature is the proof. Anyone marks the one route without auth (/health).
const (
	Session = "session"
	Runner  = "runner"
	Task    = "task"
	View    = "view"
	Anyone  = "anyone"
)

// all is every role a token can authenticate as.
var all = []string{Session, Runner, Task, View}

// Tokens maps a role token's role to the sha256 (hex) of the token: the core's tokens.json,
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
	for role, h := range t {
		if role != Session && role != Runner {
			delete(t, role) // a role an older pw wrote
			continue
		}
		if b, err := hex.DecodeString(h); err != nil || len(b) != sha256.Size {
			return nil, fmt.Errorf("tokens %s: %s is not a sha256 in hex", path, role)
		}
	}
	return t, nil
}

// HashToken is town.HashToken: how tokens.json and town.tasks store a token.
var HashToken = town.HashToken

// NewToken makes a random token: prefix + 48 hex characters. Task tokens use "pwt_".
func NewToken(prefix string) string {
	b := make([]byte, 24)
	rand.Read(b) // never fails (crypto/rand)
	return prefix + hex.EncodeToString(b)
}

// authenticate maps the bearer token to a principal. The token itself is never logged or kept.
func (s *Server) authenticate(r *http.Request) (client.Principal, bool) {
	tok, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
	if !ok || tok == "" {
		// the View: no token, a GET from this machine and the page's own origin
		return client.Principal{Role: View}, s.View != nil && view.Local(r)
	}
	h := HashToken(tok)
	for _, role := range []string{Session, Runner} {
		want := s.Tokens[role]
		if want != "" && subtle.ConstantTimeCompare([]byte(h), []byte(want)) == 1 {
			return client.Principal{Role: role}, true
		}
	}
	if s.Pool == nil {
		return client.Principal{}, false
	}
	p := client.Principal{Role: Task}
	err := s.Pool.QueryRow(r.Context(), `SELECT id, kind FROM town.tasks
		WHERE token_hash = $1 AND state = 'running' AND expires_at > now()`, h).Scan(&p.Task, &p.Kind)
	return p, err == nil
}

type ctxKey struct{}

// Who is the principal of a request that passed a guard.
func Who(r *http.Request) client.Principal {
	p, _ := r.Context().Value(ctxKey{}).(client.Principal)
	return p
}

// guard wraps h with authentication and the route's roles. A route listing Overseer also takes
// the Mayor's token; its handler must check the signed grant.
func (s *Server) guard(roles []string, h http.HandlerFunc) http.HandlerFunc {
	if slices.Contains(roles, Anyone) {
		return h
	}
	return func(w http.ResponseWriter, r *http.Request) {
		p, ok := s.authenticate(r)
		if !ok {
			fail(w, http.StatusUnauthorized, "missing, unknown or expired token (set PW_TOKEN)")
			return
		}
		if !slices.Contains(roles, p.Role) {
			fail(w, http.StatusForbidden, fmt.Sprintf("a %s token cannot do this", p.Role))
			return
		}
		if p.Role == View && r.Method != http.MethodGet {
			fail(w, http.StatusForbidden, "the View only reads")
			return
		}
		// a watch run makes tool calls and reads Town knowledge (GET only: the overseer's word)
		if p.Role == Task && p.Kind == "watch" && !strings.HasPrefix(r.URL.Path, "/v1/calls") && r.URL.Path != "/v1/whoami" &&
			!(r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/v1/know/")) {
			fail(w, http.StatusForbidden, "a watch run can only make tool calls (pw x) and read knowledge")
			return
		}
		h(w, r.WithContext(context.WithValue(r.Context(), ctxKey{}, p)))
	}
}
