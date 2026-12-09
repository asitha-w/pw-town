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
	for _, args := range [][]string{{"thread", "seen", "th-1"}, {"threads"}, {"plan", "ok", "ik1"}, {"inbox", "show", "item-1"}, {"stop"}} {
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

// An inbox item's id (item-7) stands for its long id in pw inbox show, done and reply (never in a
// reply's text), and pw inbox prints it first, then the Thread it is about, what it asks, the pull
// request and the command.
func TestInboxIDs(t *testing.T) {
	var got []string
	h := func(w http.ResponseWriter, r *http.Request) {
		got = append(got, r.Method+" "+r.URL.Path)
		switch {
		case strings.EqualFold(r.URL.Path, "/v1/id/item-7"): // the core reads it in any case
			w.Write([]byte(`{"id": "item-7", "kind": "item", "ref": "merge-shop-12"}`))
		case r.URL.Path == "/v1/inbox":
			w.Write([]byte(`[{"id": "merge-shop-12", "short": "item-7", "kind": "merge", "state": "open", "title": "Merge: investigation ik1 has a pull request for you",
				"about": "The shop is slow", "ask": "Merge it: \u001b[31mnow", "link": "https://github.com/acme/shop/pull/12", "command": "pw inbox done merge-shop-12",
				"created_at": "` + time.Now().Format(time.RFC3339) + `"}]`))
		default:
			w.Write([]byte(`{}`))
		}
	}
	for _, args := range [][]string{{"inbox", "show", "item-7"}, {"inbox", "done", "ITEM-7"}, {"reply", "item-7", "item-7"}} {
		got = nil
		if _, err := runPw(t, h, args...); err != nil {
			t.Fatalf("pw %v: %v", args, err)
		}
		if last := got[len(got)-1]; !strings.Contains(last, "/v1/inbox/merge-shop-12") {
			t.Errorf("pw %v called %v", args, got)
		}
	}
	out, err := runPw(t, h, "inbox")
	want := "item-7 · merge-shop-12 merge 0m \"The shop is slow\"\n    asks: Merge it:  [31mnow\n    pull request: https://github.com/acme/shop/pull/12\n    → pw inbox done merge-shop-12\n"
	if err != nil || out != want {
		t.Fatalf("pw inbox:\n%q\nwant\n%q", out, want)
	}
}
