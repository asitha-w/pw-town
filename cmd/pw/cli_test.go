package main

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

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
	for _, args := range [][]string{{"work", "list"}, {"inbox"}, {"reply", "item-1", "yes"}, {"stop"}} {
		_, err := runPw(t, answer(http.StatusForbidden, `{"error": "not yours"}`), args...)
		if exitCode(err) != ExitStopped {
			t.Errorf("pw %s: %v (exit %d), want exit 4", strings.Join(args, " "), err, exitCode(err))
		}
	}
}

// Every command a Control names calls its route (the API test runs those routes).
func TestControlCommandsCallTheirRoute(t *testing.T) {
	for _, c := range []client.Control{client.DefControl("fire", "watch", "zoo"), client.DefControl("pause", "watch", "zoo"), client.DefControl("resume", "watch", "zoo"),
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
