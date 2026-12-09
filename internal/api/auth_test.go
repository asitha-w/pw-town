package api

import (
	"bytes"
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/asitha-w/pw-town/internal/api/client"
	"github.com/asitha-w/pw-town/internal/store"
	"github.com/asitha-w/pw-town/internal/store/storetest"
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

// addTask inserts a town.tasks row and returns its token.
func addTask(t *testing.T, pool *pgxpool.Pool, id, kind string, expires time.Duration) string {
	t.Helper()
	tok := NewToken("pwt_")
	_, err := pool.Exec(context.Background(), `INSERT INTO town.tasks (id, kind, queue, token_hash, expires_at)
		VALUES ($1, $2, 'agents', $3, now() + $4::interval)`, id, kind, HashToken(tok), expires.String())
	if err != nil {
		t.Fatal(err)
	}
	return tok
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
	for _, kind := range []string{"step", "watch"} {
		id := "ik00001.v1.s1.1-" + kind
		p, err := client.New(ts.URL, addTask(t, pool, id, kind, time.Hour)).Whoami(ctx)
		if err != nil || p != (client.Principal{Caller: Task, Kind: kind, Task: id}) {
			t.Errorf("%s task token: whoami = %+v, %v", kind, p, err)
		}
	}
}

func TestExpiredTaskTokenIs401(t *testing.T) {
	pool := dbPool(t)
	_, ts := testServer(t, pool, routes)
	tok := addTask(t, pool, "ik00002.v1.s1.1", "step", -time.Minute)
	_, err := client.New(ts.URL, tok).Whoami(context.Background())
	if got := status(t, err); got != http.StatusUnauthorized {
		t.Fatalf("expired task token: %d, want 401", got)
	}
	tok = addTask(t, pool, "ik00002.v1.s1.2", "step", time.Hour)
	if _, err := pool.Exec(context.Background(), `UPDATE town.tasks SET state = 'done' WHERE id = 'ik00002.v1.s1.2'`); err != nil {
		t.Fatal(err)
	}
	_, err = client.New(ts.URL, tok).Whoami(context.Background())
	if got := status(t, err); got != http.StatusUnauthorized {
		t.Fatalf("token of a finished task: %d, want 401", got)
	}
}

func TestTaskMessagesArePrintedInTheBanner(t *testing.T) {
	pool := dbPool(t)
	s, ts := testServer(t, pool, routes)
	at := time.Date(2026, 11, 16, 10, 14, 0, 0, time.UTC)
	s.Messages = func(_ context.Context, p client.Principal) []client.Message {
		if p.Caller != Task {
			t.Errorf("messages asked for a %s token", p.Caller)
		}
		return []client.Message{{At: at, Text: "check the ingress too"}}
	}
	c := client.New(ts.URL, addTask(t, pool, "ik00003.v1.s1.1", "step", time.Hour))
	if _, err := c.Whoami(context.Background()); err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	c.PrintMessages(&out)
	want := "--- message from the overseer (2026-11-16T10:14Z) ---\ncheck the ingress too\n--- end of message ---\n"
	if out.String() != want {
		t.Fatalf("printed %q, want %q", out.String(), want)
	}
	m := client.New(ts.URL, callerTokens[Session])
	if _, err := m.Whoami(context.Background()); err != nil || len(m.Messages()) != 0 {
		t.Fatalf("a mayor response carried messages: %v %v", m.Messages(), err)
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
