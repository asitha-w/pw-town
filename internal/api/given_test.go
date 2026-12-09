package api

import (
	"strings"
	"testing"
)

// TestMasked: what has the shape of a token is replaced in a shown prompt, and nothing else is.
func TestMasked(t *testing.T) {
	plain := "Investigation goal: why does shop/api restart? See https://github.com/vanaheim/shop/pull/12 and commit 4be2e8c1d0aa."
	if got := masked(plain); got != plain {
		t.Fatalf("plain text changed: %q", got)
	}
	for _, tok := range []string{
		"ghp_" + strings.Repeat("a1B2", 9), "github_pat_" + strings.Repeat("a1B2_", 8), "gho_" + strings.Repeat("Zz09", 9),
		"pwt_" + strings.Repeat("k3", 12), "pws_abcdefgh1234", "sk-ant-" + strings.Repeat("x9-", 12), "AKIA" + strings.Repeat("Q7", 8),
		"eyJ" + strings.Repeat("a", 20) + "." + strings.Repeat("b", 30) + "." + strings.Repeat("c", 30),
		"-----BEGIN OPENSSH PRIVATE KEY-----\nb3BlbnNzaC1rZXk\n-----END OPENSSH PRIVATE KEY-----",
	} {
		got := masked("the worker printed " + tok + " in its result")
		if strings.Contains(got, tok) || !strings.Contains(got, "[masked: looks like a token]") || !strings.HasPrefix(got, "the worker printed ") {
			t.Errorf("%q not masked: %q", tok, got)
		}
	}
	if got := masked("Authorization: Bearer " + strings.Repeat("t0k", 10)); strings.Contains(got, "t0kt0k") {
		t.Errorf("bearer value not masked: %q", got)
	}
}
