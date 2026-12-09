package client

import (
	"bytes"
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestErrorsCarryStatusAndMessage(t *testing.T) {
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer tok" {
			t.Errorf("Authorization = %q", r.Header.Get("Authorization"))
		}
		w.WriteHeader(http.StatusForbidden)
		w.Write([]byte(`{"error":"a runner token cannot do this"}`))
	}))
	defer ts.Close()
	_, err := New(ts.URL, "tok").Whoami(context.Background())
	var e *Error
	if !errors.As(err, &e) || e.Status != http.StatusForbidden || e.Msg != "a runner token cannot do this" {
		t.Fatalf("err = %v", err)
	}
}

func TestUnreachableCoreSaysSo(t *testing.T) {
	ts := httptest.NewServer(http.NotFoundHandler())
	ts.Close()
	if _, err := New(ts.URL, "tok").Whoami(context.Background()); err == nil || !bytes.Contains([]byte(err.Error()), []byte("core unreachable")) {
		t.Fatalf("err = %v", err)
	}
}

func TestMessagesArePrintedInTheBanner(t *testing.T) {
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte(`{"role":"task","messages":[{"at":"2026-11-16T10:14:00Z","text":"check the ingress too"}]}`))
	}))
	defer ts.Close()
	c := New(ts.URL, "tok")
	if p, err := c.Whoami(context.Background()); err != nil || p.Caller != "task" {
		t.Fatalf("whoami = %+v %v", p, err)
	}
	var out bytes.Buffer
	c.PrintMessages(&out)
	want := "--- message from the overseer (2026-11-16T10:14Z) ---\ncheck the ingress too\n--- end of message ---\n"
	if out.String() != want {
		t.Fatalf("printed %q, want %q", out.String(), want)
	}
}

func TestFromEnv(t *testing.T) {
	t.Setenv("PW_TOKEN", "")
	if _, err := FromEnv(); err == nil {
		t.Fatal("FromEnv without PW_TOKEN made a client")
	}
	t.Setenv("PW_TOKEN", "tok")
	t.Setenv("PW_CORE_URL", "http://core:8080/")
	if c, err := FromEnv(); err != nil || c.URL != "http://core:8080" {
		t.Fatalf("FromEnv = %+v %v", c, err)
	}
}

// A runner shares one client across goroutines: no race (go test -race), and the messages it
// keeps are bounded.
func TestSharedClientIsSafeAndBounded(t *testing.T) {
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Pw-Now", "1")
		w.Write([]byte(`{"messages": [{"text": "m"}]}`))
	}))
	defer ts.Close()
	c := New(ts.URL, "tok")
	done := make(chan struct{})
	for range 8 {
		go func() {
			defer func() { done <- struct{}{} }()
			for range 20 {
				c.Do(context.Background(), http.MethodGet, "/x", nil, nil)
				c.LastHeader().Get("X-Pw-Now")
				c.Messages()
			}
		}()
	}
	for range 8 {
		<-done
	}
	if n := len(c.Messages()); n != maxMessages {
		t.Fatalf("%d messages kept, want %d", n, maxMessages)
	}
}

// TestSpend: the spend line says only what the runs reported, and no limit that stops nothing.
func TestSpend(t *testing.T) {
	for _, c := range []struct {
		t    TownLine
		want string
	}{
		{TownLine{LimitUSD: 20}, "no agent run today"},
		{TownLine{Runs: 4, Tokens: 1200, LimitUSD: 20}, "4 agent runs, 1200 tokens today, no cost reported"},
		{TownLine{Runs: 3, TodayUSD: 0.0042, LimitUSD: 20}, "$0.0042 of $20.00 today (3 agent runs)"},
		{TownLine{Runs: 3, TodayUSD: 2.5, LimitUSD: 10000}, "$2.50 today (3 agent runs)"},
	} {
		if got := c.t.Spend(); got != c.want {
			t.Errorf("%+v: %q, want %q", c.t, got, c.want)
		}
	}
}
