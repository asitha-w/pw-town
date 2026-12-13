package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
)

// TestResultMayorFlags: a Mayor with only Bash and pw gives its plan inline and its verdict by flags.
func TestResultMayorFlags(t *testing.T) {
	b, err := resultBody("", nil, 0, "", "goal: g\nsteps:\n  - {id: A, do: agent, prompt: p}", "", false)
	if err != nil || string(b) != `{"plan":{"goal":"g","steps":[{"do":"agent","id":"A","prompt":"p"}]}}` {
		t.Fatalf("plan %s %v", b, err)
	}
	b, err = verdictBody("answer", "it's the config map", "none", "", "", "", "", "id: playbook/stuck-sink\nworked: false\nnote: the lease was fine\nlimits: never restart twice", []string{"call-1=rollout history"}, nil)
	var v map[string]any
	json.Unmarshal(b, &v)
	if err != nil || v["answer"] != "it's the config map" || v["action"] != "none" || v["evidence"].([]any)[0].(map[string]any)["call"] != "call-1" {
		t.Fatalf("answer %s %v", b, err)
	}
	if rb := v["playbook"].(map[string]any); rb["id"] != "playbook/stuck-sink" || rb["worked"] != false ||
		rb["fields"].(map[string]any)["limits"] != "never restart twice" {
		t.Fatalf("playbook report %s", b)
	}
	b, _ = verdictBody("more", "", "", "steps:\n  - {id: D, do: agent, prompt: events}", "", "need events", "", "", nil, nil)
	if string(b) != `{"steps":[{"do":"agent","id":"D","prompt":"events"}],"verdict":"more","why":"need events"}` {
		t.Fatalf("more %s", b)
	}
	b, _ = verdictBody("more", "", "", "", "", "answering A", "", "", nil, []string{"A=shop-eu"})
	if string(b) != `{"replies":{"A":"shop-eu"},"verdict":"more","why":"answering A"}` {
		t.Fatalf("replies %s", b)
	}
}

// TestResultFollowingFlags: a worker names the pull request it opened and the read that proves
// its change by flags.
func TestResultFollowingFlags(t *testing.T) {
	b, _ := resultBody("opened it", []string{"call-1=gh pr create"}, 0.9, "", "", "", true)
	b, err := following(b, "o/shop#12", "restart web", "{connection: kube, command: [kubectl, get, deploy/web], shows: 1/1}")
	if err != nil || string(b) != `{"confidence":0.9,"evidence":[{"call":"call-1","note":"gh pr create"}],"finding":"opened it",`+
		`"pull_request":{"after_merge":"restart web","number":12,"repo":"o/shop"},"verify":{"command":["kubectl","get","deploy/web"],"connection":"kube","shows":"1/1"}}` {
		t.Fatalf("%s %v", b, err)
	}
	if _, err := following(b, "o/shop", "", ""); err == nil {
		t.Fatal("a pull request with no number was taken")
	}
}

// TestQuestionLimitExits3: the core's 429 (the step's questions are used up) is exit code 3.
func TestQuestionLimitExits3(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusTooManyRequests)
		w.Write([]byte(`{"error": "this step has asked 2 questions: answer with what you have (pw result)"}`))
	}))
	defer srv.Close()
	t.Setenv("PW_TOKEN", "x")
	t.Setenv("PW_CORE_URL", srv.URL)
	t.Chdir(t.TempDir())
	cl = nil
	defer func() { cl = nil }()
	root := newRoot()
	root.SetArgs([]string{"question", "which?", "--notes", "n"})
	if err := root.Execute(); exitCode(err) != ExitLimit {
		t.Fatalf("err %v, code %d", err, exitCode(err))
	}
}
