package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
)

// TestPlanSubmitRefusedExits1: the core's 409 (no open plan row: already given) is exit code 1
// with the core's line.
func TestPlanSubmitRefusedExits1(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusConflict)
		w.Write([]byte(`{"error": "investigation ik1 is not waiting for a plan (it is investigating)"}`))
	}))
	defer srv.Close()
	t.Setenv("PW_TOKEN", "x")
	t.Setenv("PW_CORE_URL", srv.URL)
	t.Chdir(t.TempDir())
	cl = nil
	defer func() { cl = nil }()
	f := filepath.Join(t.TempDir(), "plan.yaml")
	os.WriteFile(f, []byte("goal: g\nsteps: []\n"), 0o644)
	root := newRoot()
	root.SetArgs([]string{"plan", "submit", "ik1", f})
	err := root.Execute()
	if err == nil || exitCode(err) != ExitError {
		t.Fatalf("err %v, code %d", err, exitCode(err))
	}
}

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
