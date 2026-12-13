package town

import (
	"os"
	"strings"
	"testing"
)

func valid(t *testing.T) *Config {
	t.Helper()
	c, err := Parse(mustRead("testdata/valid.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func withValid(t *testing.T, edit string) *Config {
	t.Helper()
	b, _ := os.ReadFile("testdata/valid.yaml")
	old, new, _ := strings.Cut(edit, " => ")
	if !strings.Contains(string(b), old) {
		t.Fatalf("fixture has no %q", old)
	}
	c, err := Parse([]byte(strings.Replace(string(b), old, new, 1)))
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func TestValidRoundTrips(t *testing.T) {
	c := valid(t)
	if ps := c.Validate(); len(ps) > 0 {
		t.Fatalf("valid fixture: %v", ps)
	}
	b, err := c.Marshal()
	if err != nil {
		t.Fatal(err)
	}
	want, _ := os.ReadFile("testdata/valid.yaml")
	if string(b) != string(want) {
		t.Fatalf("round trip differs:\n%s", b)
	}
}

func TestUnknownKeyRefused(t *testing.T) {
	if _, err := Parse([]byte("version: 1\nnmae: x\n")); err == nil {
		t.Fatal("unknown key accepted")
	}
}

func TestRules(t *testing.T) {
	for _, tc := range []struct{ edit, want string }{
		{"name: home => name: Home!", "name"},
		{"      - agents:staff => " + "      - agents:Bad", "is not agents"},
		{"      - watches => " + "      - agents", "agents think in a container"},
		{"      - agents:staff => " + "      - calls", "a local or remote runner serves calls"},
		{"  - name: local => " + "  - name: workers", "defined twice"},
		{"    where: docker => " + "    where: remote", "agents think in a container"},
		{"    where: docker => " + "    where: ship", "must be local, docker or remote"},
		{"      - runner-x7f3k2 => " + "      - runner-a1b2c3", "used twice"},
		{"    tool: gh => " + "    tool: helm", "must be kubectl, az, gh or gcx"},
		{"  run_usd: 1 => " + "  run_usd: 0", "every limit must be positive"},
		{"  on_question_timeout: assume => " + "  on_question_timeout: maybe", "assume or fail"},
		{"    changes: propose => " + "    changes: always", "none, propose or finish"},
		{"    changes: propose => " + "    reads: [kubectl get]", "must be a gh command"},
		{"  finish_after: 3 => " + "  finish_after: 0", "at least 1"},
		{"    changes: propose => " + "    runner: workers", "must name a local or remote runner that serves calls"},
		{"  flood: 10 => " + "  flood: 0", "at least 1"},
	} {
		c := withValid(t, tc.edit)
		found := false
		for _, p := range c.Errors() {
			found = found || strings.Contains(p.String(), tc.want)
		}
		if !found {
			t.Errorf("edit %q: want a problem with %q, got %v", tc.edit, tc.want, c.Validate())
		}
	}
}

func mustRead(p string) []byte {
	b, err := os.ReadFile(p)
	if err != nil {
		panic(err)
	}
	return b
}
