package doctor

import (
	"strings"
	"testing"
)

// TestNoKeychainCheck: the overseer key is a passphrase-sealed file, so pw doctor no longer
// asks for secret-tool.
func TestNoKeychainCheck(t *testing.T) {
	t.Setenv("PATH", t.TempDir())
	for _, c := range Install("", nil) {
		if c.Name == "keychain" || strings.Contains(c.Fix, "libsecret") {
			t.Fatalf("a keychain check: %+v", c)
		}
	}
}
