package runner

import (
	"context"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/asitha-w/pw-town/internal/api/client"
)

// B7: a result line over 1 MB (a long answer) still gives the run's cost.
func TestLongResultLineKeepsCost(t *testing.T) {
	var p progress
	line := fmt.Sprintf(`{"type":"result","subtype":"success","result":%q,"total_cost_usd":0.42}`+"\n", strings.Repeat("x", 3<<20))
	for b := []byte(line); len(b) > 0; b = b[min(len(b), 64<<10):] {
		p.Write(b[:min(len(b), 64<<10)])
	}
	if r := p.last(); r.Cost != 0.42 {
		t.Fatalf("cost %v, want 0.42", r.Cost)
	}
}

// B7: a transcript upload that keeps failing does not sleep after its last try.
func TestUploadDoesNotSleepAfterLastTry(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { http.Error(w, "no", 500) }))
	defer srv.Close()
	dir := t.TempDir()
	os.WriteFile(filepath.Join(dir, "stream.jsonl"), []byte("{}\n"), 0o644)
	s := &Steps{Env: &Env{Core: client.New(srv.URL, "t"), Log: slog.New(slog.DiscardHandler)}}
	start := time.Now()
	s.upload(context.Background(), "work_a1.A.1", dir)
	if d := time.Since(start); d > 9*time.Second { // 1 s + 2 s between tries, for each of two files (12 s with a sleep after the last)
		t.Fatalf("upload took %s", d)
	}
}
