package know

import (
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// TestMaskedCoversEveryTokenTheTownMints: every token prefix written in the town's code ("pwc_",
// "pwt_" …) is masked, found by reading the source, so a new kind of token cannot be missed.
func TestMaskedCoversEveryTokenTheTownMints(t *testing.T) {
	prefix := regexp.MustCompile(`"(pw[a-z]_)"`)
	found := map[string]bool{}
	filepath.WalkDir("../..", func(p string, d fs.DirEntry, err error) error {
		if err == nil && !d.IsDir() && strings.HasSuffix(p, ".go") && !strings.HasSuffix(p, "_test.go") {
			b, _ := os.ReadFile(p)
			for _, m := range prefix.FindAllSubmatch(b, -1) {
				found[string(m[1])] = true
			}
		}
		return nil
	})
	for _, want := range []string{"pws_", "pwr_", "pwt_", "pwc_", "pwi_"} {
		if !found[want] {
			t.Errorf("the source no longer mints %s: is the scan still reading it?", want)
		}
	}
	for p := range found {
		tok := p + "0123456789abcdef0123456789abcdef"
		if got := Masked("token " + tok + " here"); strings.Contains(got, tok) {
			t.Errorf("a %s token is not masked: %q", p, got)
		}
	}
	if got := Masked("roles pw_core and pw_dbos"); got != "roles pw_core and pw_dbos" {
		t.Errorf("a role name was masked: %q", got)
	}
}
