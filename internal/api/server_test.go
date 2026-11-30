package api

import (
	"testing"

	"github.com/asitha-w/pw-town/internal/store/storetest"
	"github.com/asitha-w/pw-town/internal/town"
)

// testTown is a town folder (no discovery) and a fresh test database.
func testTown(t *testing.T) (string, string) {
	t.Helper()
	_, dbURL := storetest.New(t)
	dir := t.TempDir()
	if _, _, err := town.Init(dir, town.InitOptions{Name: "test", NoDiscover: true}); err != nil {
		t.Fatal(err)
	}
	return dir, dbURL
}
