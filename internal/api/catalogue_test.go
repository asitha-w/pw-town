package api

import (
	"slices"
	"strings"
	"testing"

	"github.com/asitha-w/pw-town/internal/town"
)

// TestCatalogue holds the catalogue together: every problem found by the core has a check here,
// every problem found by the CLI is in town.LocalIDs, and no check names a problem the catalogue
// does not have.
func TestCatalogue(t *testing.T) {
	for id, kind := range town.Catalogue {
		if _, core := coreChecks[id]; strings.Contains(kind.FoundBy, "core") != core {
			t.Errorf("%s: found by %q, core check %v", id, kind.FoundBy, core)
		}
		if local := slices.Contains(town.LocalIDs, id); strings.Contains(kind.FoundBy, "CLI") != local {
			t.Errorf("%s: found by %q, CLI check %v", id, kind.FoundBy, local)
		}
	}
	for id := range coreChecks {
		if _, ok := town.Catalogue[id]; !ok {
			t.Errorf("core check %s is not in the catalogue", id)
		}
	}
}
