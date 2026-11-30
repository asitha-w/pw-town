package watch

import (
	"fmt"
	"slices"
	"testing"
)

func fs(keys ...string) []Finding {
	out := make([]Finding, len(keys))
	for i, k := range keys {
		out[i] = Finding{Key: k, Summary: "s " + k}
	}
	return out
}

func newKeys(c Changes) []string {
	var ks []string
	for _, f := range c.New {
		ks = append(ks, f.Key)
	}
	return ks
}

func TestPlan(t *testing.T) {
	open := []OpenCase{{ID: "cs-a", Key: "a"}, {ID: "cs-b", Key: "b"}, {ID: "cs-c", Key: "c", Cleared: true}}

	c := Plan(open, fs("a", "c", "d", "d"), true, 10)
	if !slices.Equal(newKeys(c), []string{"d"}) || len(c.Feed) != 2 || c.Feed["cs-c"].Key != "c" || !slices.Equal(c.Clear, []string{"cs-b"}) {
		t.Fatalf("dedup/feed/clear: %+v", c)
	}
	if c := Plan(open, nil, false, 10); len(c.New)+len(c.Feed)+len(c.Clear) != 0 {
		t.Fatalf("a failed run changed %+v", c)
	}
	if c := Plan(open, nil, true, 10); !slices.Equal(c.Clear, []string{"cs-a", "cs-b"}) {
		t.Fatalf("an empty good run clears every printed key: %+v", c)
	}

	var many []string
	for i := range 12 {
		many = append(many, fmt.Sprintf("k%d", i))
	}
	c = Plan(open, fs(append(many, "a")...), true, 10)
	if len(c.New) != 0 || len(c.Flood) != 12 || c.FloodCase != "" || c.Feed["cs-a"].Key != "a" {
		t.Fatalf("flood opens one Case: %+v", c)
	}
	withFlood := append(open, OpenCase{ID: "cs-f", Key: "w/flood", Flood: true})
	c = Plan(withFlood, fs(append(many, "x")...), true, 10)
	if len(c.New) != 0 || c.FloodCase != "cs-f" || len(c.Flood) != 13 {
		t.Fatalf("an open flood only refreshes: %+v", c)
	}
	c = Plan(withFlood, fs("a", "x", "y"), true, 10)
	if c.EndFlood != "cs-f" || !slices.Equal(newKeys(c), []string{"x", "y"}) {
		t.Fatalf("under the limit the flood ends and the rest opens: %+v", c)
	}
	if c := Plan(withFlood, nil, false, 10); c.EndFlood != "" {
		t.Fatal("a failed run ended the flood")
	}
}
