package api

import (
	"context"
	"encoding/hex"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/asitha-w/pw-town/internal/api/client"
	"github.com/asitha-w/pw-town/internal/store"
	"github.com/asitha-w/pw-town/internal/store/storetest"
	"github.com/asitha-w/pw-town/internal/view"
)

var callerTokens = map[string]string{Session: NewToken("pwm_"), Runner: NewToken("pwr_")}

func testServer(t *testing.T, pool *pgxpool.Pool, rs []route) (*Server, *httptest.Server) {
	t.Helper()
	tok := Tokens{}
	for caller, v := range callerTokens {
		tok[caller] = HashToken(v)
	}
	s := &Server{Pool: pool, Tokens: tok, Version: "test"}
	ts := httptest.NewServer(s.mux(rs))
	t.Cleanup(ts.Close)
	return s, ts
}

func dbPool(t *testing.T) *pgxpool.Pool {
	t.Helper()
	pool, _ := storetest.New(t)
	if err := store.Migrate(context.Background(), pool); err != nil {
		t.Fatal(err)
	}
	return pool
}

func status(t *testing.T, err error) int {
	t.Helper()
	var e *client.Error
	if errors.As(err, &e) {
		return e.Status
	}
	if err != nil {
		t.Fatal(err)
	}
	return http.StatusOK
}

func TestNoTokenIs401(t *testing.T) {
	_, ts := testServer(t, nil, routes)
	for _, tok := range []string{"", "not-a-token"} {
		_, err := client.New(ts.URL, tok).Whoami(context.Background())
		if got := status(t, err); got != http.StatusUnauthorized {
			t.Errorf("token %q: status %d, want 401", tok, got)
		}
	}
}

func TestEachRoleReachesWhoami(t *testing.T) {
	pool := dbPool(t)
	_, ts := testServer(t, pool, routes)
	ctx := context.Background()
	for caller, tok := range callerTokens {
		p, err := client.New(ts.URL, tok).Whoami(ctx)
		if err != nil || p.Caller != caller {
			t.Errorf("%s token: whoami = %+v, %v", caller, p, err)
		}
	}
}

// A run token is the run's workflow id with an HMAC only the core can make: a made-up one, or one
// for a workflow DBOS does not hold, is refused.
func TestForgedRunTokenIs401(t *testing.T) {
	s, ts := testServer(t, nil, routes)
	for _, tok := range []string{"pwt_" + hex.EncodeToString([]byte("work:x:1.A.1")) + "_00", s.runToken("work:x:1.A.1"), "pwt_zz_zz"} {
		_, err := client.New(ts.URL, tok).Whoami(context.Background())
		if got := status(t, err); got != http.StatusUnauthorized {
			t.Errorf("token %q: status %d, want 401", tok, got)
		}
	}
}

func TestHealthNeedsNoToken(t *testing.T) {
	pool := dbPool(t)
	_, ts := testServer(t, pool, routes)
	var h map[string]string
	if _, err := client.New(ts.URL, "").Do(context.Background(), http.MethodGet, "/health", nil, &h); err != nil {
		t.Fatal(err)
	}
	if h["core"] != "up" || h["db"] != "ok" || h["dbos"] != "not launched" {
		t.Fatalf("health = %v", h)
	}
	_, ts = testServer(t, nil, routes)
	if _, err := client.New(ts.URL, "").Do(context.Background(), http.MethodGet, "/health", nil, nil); status(t, err) != http.StatusServiceUnavailable {
		t.Fatalf("health without a database: %v, want 503", err)
	}
}

func TestLoadTokens(t *testing.T) {
	dir := t.TempDir()
	write := func(body string) string {
		p := filepath.Join(dir, "tokens.json")
		if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		return p
	}
	h := HashToken("x")
	if tok, err := LoadTokens(write(`{"session":"` + h + `","runner":"` + h + `"}`)); err != nil || tok[Session] != h {
		t.Fatalf("LoadTokens = %v, %v", tok, err)
	}
	for _, bad := range []string{`{"session":"plaintext-token"}`, `[`} {
		if _, err := LoadTokens(write(bad)); err == nil {
			t.Errorf("LoadTokens accepted %s", bad)
		} else if strings.Contains(err.Error(), "plaintext-token") {
			t.Errorf("LoadTokens error repeats the token: %v", err)
		}
	}
}

// TestPageReadsTokenless: with the page on, a GET from this machine reads the page's routes with no
// token; another host name, another origin, a writeare refused,
// and with no page nothing is read tokenless.
func TestPageReadsTokenless(t *testing.T) {
	s, _ := hallServer(t)
	h := s.mux(routes)
	try := func(method, host, path, origin string) int {
		r := httptest.NewRequest(method, "http://"+host+path, strings.NewReader("{}"))
		if origin != "" {
			r.Header.Set("Origin", origin)
		}
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		return w.Code
	}
	if c := try("GET", "127.0.0.1:7700", "/v1/defs", ""); c != http.StatusUnauthorized {
		t.Fatalf("no page, tokenless: %d", c)
	}
	s.View = view.New(s, "t")
	for _, c := range []struct {
		method, host, path, origin string
		ok                         bool
	}{
		{"GET", "127.0.0.1:7700", "/v1/defs", "", true},
		{"GET", "localhost:7700", "/v1/defs", "http://localhost:7700", true},
		{"GET", "evil.example:7700", "/v1/defs", "", false},
		{"GET", "127.0.0.1:7700", "/v1/defs", "http://evil.example", false},
		{"POST", "127.0.0.1:7700", "/v1/defs", "", false},
	} {
		if got := try(c.method, c.host, c.path, c.origin); (got == http.StatusOK) != c.ok {
			t.Errorf("%+v: %d", c, got)
		}
	}
}
