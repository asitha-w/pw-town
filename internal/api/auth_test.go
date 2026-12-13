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
	"github.com/asitha-w/pw-town/internal/town"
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
		_, err := client.New(ts.URL, tok).Do(context.Background(), http.MethodGet, "/v1/whoami", nil, nil)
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
		var p client.Principal
		_, err := client.New(ts.URL, tok).Do(ctx, http.MethodGet, "/v1/whoami", nil, &p)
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
		_, err := client.New(ts.URL, tok).Do(context.Background(), http.MethodGet, "/v1/whoami", nil, nil)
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

// TestPageReadsTokenless: with the page on, a GET that holds the page's key (the link pw up and
// pw now print, then its cookie) reads the page and its data with no token; a request without it is
// refused whatever Host it names (a container on the town's network reaches the core and can name
// localhost); another host name, another origin, a write are refused; with no page nothing is read
// tokenless.
func TestPageReadsTokenless(t *testing.T) {
	s, _ := hallServer(t)
	s.Tokens = Tokens{Session: HashToken("pws_x")}
	h := s.Handler()
	key := town.PageKey(HashToken("pws_x"))
	try := func(method, host, path, origin, cookie string) *httptest.ResponseRecorder {
		r := httptest.NewRequest(method, "http://"+host+path, strings.NewReader("{}"))
		if origin != "" {
			r.Header.Set("Origin", origin)
		}
		if cookie != "" {
			r.AddCookie(&http.Cookie{Name: "pw_page_" + key[:8], Value: cookie})
		}
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		return w
	}
	if c := try("GET", "127.0.0.1:7700", "/v1/defs", "", key).Code; c != http.StatusUnauthorized {
		t.Fatalf("no page, tokenless: %d", c)
	}
	s.View = view.New(s, "t")
	s.View.Key = key
	h = s.Handler()
	link := try("GET", "127.0.0.1:7700", "/?key="+key, "", "")
	if c := link.Result().Cookies(); link.Code != http.StatusSeeOther || link.Header().Get("Location") != "/" || len(c) != 1 || c[0].Value != key ||
		!c[0].HttpOnly || c[0].SameSite != http.SameSiteStrictMode {
		t.Fatalf("the link: %d %v %v", link.Code, link.Header(), c)
	}
	for _, c := range []struct {
		method, host, path, origin, cookie string
		ok                                 bool
	}{
		{"GET", "127.0.0.1:7700", "/v1/defs", "", key, true},
		{"GET", "localhost:7700", "/v1/defs", "http://localhost:7700", key, true},
		{"GET", "127.0.0.1:7700", "/static/townhall.js", "", key, true},
		{"GET", "localhost:8080", "/static/townhall.js", "", "", false},
		{"GET", "localhost:8080", "/v1/defs", "", "", false}, // from the compose network: http://core:8080 with a forged Host
		{"GET", "localhost:8080", "/v1/records/1", "", "", false},
		{"GET", "localhost:8080", "/", "", "", false},
		{"GET", "localhost:8080", "/?key=wrong", "", "", false},
		{"GET", "127.0.0.1:7700", "/v1/defs", "", "wrong", false},
		{"GET", "evil.example:7700", "/v1/defs", "", key, false},
		{"GET", "127.0.0.1:7700", "/v1/defs", "http://evil.example", key, false},
		{"POST", "127.0.0.1:7700", "/v1/defs", "", key, false},
	} {
		if got := try(c.method, c.host, c.path, c.origin, c.cookie).Code; (got == http.StatusOK) != c.ok {
			t.Errorf("%+v: %d", c, got)
		}
	}
}
