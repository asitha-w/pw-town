// Package runes holds the one rune-safe cut every package uses; it imports nothing of the town.
package runes

import "unicode/utf8"

// Cut keeps at most n bytes of s, cut on a rune boundary, and adds tail when it cuts: Postgres
// rejects text that ends inside a rune (SQLSTATE 22021).
func Cut(s string, n int, tail string) string {
	if len(s) <= n {
		return s
	}
	s = s[:max(n, 0)]
	for len(s) > 0 && !utf8.ValidString(s) {
		s = s[:len(s)-1]
	}
	return s + tail
}
