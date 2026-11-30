package runes

import (
	"strings"
	"testing"
	"unicode/utf8"
)

func TestCutKeepsRunes(t *testing.T) {
	s := strings.Repeat("ø", 10) // 2 bytes each
	for n := 0; n <= len(s)+1; n++ {
		c := Cut(s, n, "…")
		if !utf8.ValidString(c) || len(strings.TrimSuffix(c, "…")) > n {
			t.Errorf("Cut(%d) = %q", n, c)
		}
	}
	if Cut("abc", 3, "…") != "abc" || Cut("abcdef", 2, "…") != "ab…" || Cut("aøb", 2, "") != "a" {
		t.Error("Cut")
	}
}
