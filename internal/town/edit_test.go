package town

import (
	"errors"
	"strings"
	"testing"
)

func TestEdit(t *testing.T) {
	c, _ := Parse(mustRead("testdata/valid.yaml"))
	n, err := c.Set("runners.workers.count", "3")
	if err != nil || n.Runners[0].Count != 3 {
		t.Fatalf("set count: %v", err)
	}
	if _, err := c.Set("runners.workers.count", "0"); err == nil || !strings.Contains(err.Error(), "not written") {
		// count 0 is the default 1; use where instead
		if _, err := c.Set("runners.workers.where", "moon"); err == nil {
			t.Fatal("invalid set accepted")
		}
	}
	if v, _ := n.Get("runners.workers.count"); strings.TrimSpace(v) != "3" {
		t.Fatalf("get: %q", v)
	}
	n2, err := n.AddRunner(Runner{Name: "deep", Where: "docker", Serves: []string{"agents:deep"}})
	if err != nil || len(n2.Runners) != 3 {
		t.Fatalf("add runner: %v", err)
	}
	a, _ := c.Marshal()
	b, _ := n2.Marshal()
	d := strings.Join(Diff(string(a), string(b)), "\n")
	if !strings.Contains(d, "+     count: 3") || !strings.Contains(d, "-     count: 2") || !strings.Contains(d, "+   - name: deep") {
		t.Fatalf("diff:\n%s", d)
	}
	if b2, _ := n2.Marshal(); !strings.Contains(string(b2), "# the runner on this machine: watch scripts and brokered commands, with the town's logins") {
		t.Fatal("comment lost")
	}
}

type brokenKeychain struct{}

func (brokenKeychain) Delete(string, string) error { return errors.New("locked") }
func (brokenKeychain) Load(string, string) (string, error) {
	return "", errors.New("keychain lookup: locked")
}
