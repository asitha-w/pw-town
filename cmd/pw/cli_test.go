package main

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/asitha-w/pw-town/internal/api/client"
)

// runPw runs pw against a fake core that answers each request with h.
func runPw(t *testing.T, h http.HandlerFunc, args ...string) (string, error) {
	t.Helper()
	srv := httptest.NewServer(h)
	defer srv.Close()
	t.Setenv("PW_TOKEN", "x")
	t.Setenv("PW_CORE_URL", srv.URL)
	t.Chdir(t.TempDir())
	cl = nil
	defer func() { cl = nil }()
	var out bytes.Buffer
	root := newRoot()
	root.SetOut(&out)
	root.SetArgs(args)
	err := root.Execute()
	return out.String(), err
}

func answer(code int, body string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(code)
		w.Write([]byte(body))
	}
}

// A refusal (403) is exit 4 whichever command meets it.
func TestForbiddenExits4(t *testing.T) {
	for _, args := range [][]string{{"thread", "close", "th-1"}, {"threads"}, {"plan", "ok", "ik1"}, {"inbox", "show", "rq-1"}, {"stop"}} {
		_, err := runPw(t, answer(http.StatusForbidden, `{"error": "not yours"}`), args...)
		if exitCode(err) != ExitStopped {
			t.Errorf("pw %s: %v (exit %d), want exit 4", strings.Join(args, " "), err, exitCode(err))
		}
	}
}

func TestReinvestigatePrintsTheInvestigation(t *testing.T) {
	out, err := runPw(t, answer(http.StatusOK, `{"investigation": "ik7q2m9"}`), "thread", "reinvestigate", "th-1")
	if err != nil || !strings.HasPrefix(out, "ik7q2m9\nthread th-1;") {
		t.Fatalf("%q %v", out, err)
	}
}

// pw inbox --wait gives up at once when the core refuses (a bad token), instead of waiting out
// its timeout in silence.
func TestInboxWaitStopsOnRefusal(t *testing.T) {
	start := time.Now()
	_, err := runPw(t, answer(http.StatusUnauthorized, `{"error": "bad token"}`), "inbox", "--wait", "--timeout", "30s")
	if err == nil || !strings.Contains(err.Error(), "bad token") || time.Since(start) > 10*time.Second {
		t.Fatalf("%v after %s", err, time.Since(start))
	}
}

func TestNoThreadsSaysSo(t *testing.T) {
	out, err := runPw(t, answer(http.StatusOK, `[]`), "threads")
	if err != nil || out != "No Threads.\n" {
		t.Fatalf("%q %v", out, err)
	}
}

// Every command the page shows calls the route its Control names (the API test runs those routes).
func TestControlCommandsCallTheirRoute(t *testing.T) {
	for _, c := range []client.Control{client.StopControl("ik1abcd"), client.ReinvestigateControl("th-x"),
		client.DefControl("fire", "watch", "zoo"), client.DefControl("pause", "watch", "zoo"), client.DefControl("resume", "watch", "zoo"),
		client.DefControl("fire", "job", "budget"), client.DefControl("pause", "job", "budget"), client.DefControl("resume", "job", "budget")} {
		var got string
		args := strings.Fields(c.Cmd)
		_, err := runPw(t, func(w http.ResponseWriter, r *http.Request) {
			got = r.Method + " " + r.URL.EscapedPath()
			w.Write([]byte(`{"investigation": "ik1abcd"}`))
		}, args[1:]...)
		if err != nil || args[0] != "pw" || got != "POST "+c.Path {
			t.Errorf("%s: %v, called %q, want POST %s", c.Cmd, err, got, c.Path)
		}
	}
}
