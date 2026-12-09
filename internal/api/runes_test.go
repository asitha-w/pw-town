package api

import (
	"context"
	"strings"
	"testing"

	"github.com/asitha-w/pw-town/internal/api/client"
)

// W4: a cut at a byte count must not split a rune, or Postgres rejects the text (SQLSTATE 22021).
func TestThreadTitleCutKeepsRunes(t *testing.T) {
	pool := dbPool(t)
	_, ts := testServer(t, pool, routes)
	title := "a" + strings.Repeat("ø", 100) // 201 bytes; byte 120 falls inside a rune
	var tp Thread
	if err := post(context.Background(), client.New(ts.URL, callerTokens[Session]), "/v1/threads", map[string]any{"title": title}, &tp); err != nil {
		t.Fatal(err)
	}
	if tp.Title != title[:119] {
		t.Errorf("title = %q", tp.Title)
	}
}
