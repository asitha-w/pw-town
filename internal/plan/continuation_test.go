package plan

import (
	"flag"
	"os"
	"testing"
	"time"
)

var update = flag.Bool("update", false, "rewrite golden files")

// TestContinuationPrompt pins the prompt of a parked step's continuation.
func TestContinuationPrompt(t *testing.T) {
	got := ContinuationPrompt("Investigation goal: why is checkout slow\n\nYour step (A): find the latency source\n",
		Park{Question: "Which namespace runs checkout: shop-eu or shop-us?", Notes: "No data gathered yet.", Options: []string{"shop-eu", "shop-us"}},
		"session", time.Date(2026, 11, 25, 10, 14, 0, 0, time.UTC), "shop-eu", []string{"Look at the last hour only."})
	const golden = "testdata/continuation.golden"
	if *update {
		os.WriteFile(golden, []byte(got), 0o644)
	}
	want, err := os.ReadFile(golden)
	if err != nil || got != string(want) {
		t.Fatalf("continuation prompt differs from %s (go test -run TestContinuationPrompt -update):\n%s", golden, got)
	}
}
