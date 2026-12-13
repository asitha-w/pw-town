package runner

import (
	"fmt"
	"os"
	"strings"

	"github.com/asitha-w/pw-town/internal/town"
)

// ErrRefused is a start-up check that failed (exit code 2).
type ErrRefused struct{ Msg string }

func (e *ErrRefused) Error() string { return e.Msg }

func refuse(f string, a ...any) error { return &ErrRefused{fmt.Sprintf(f, a...)} }

// InContainer reports whether this process runs in a container; tests replace it.
var InContainer = func() bool {
	_, err := os.Stat("/.dockerenv")
	return err == nil || os.Getenv("PW_IN_CONTAINER") == "1"
}

// Check runs a runner's start-up checks and returns the runner's entry and executor id.
func Check(dir string, c *town.Config, name string, index int) (town.Runner, string, error) {
	var r town.Runner
	found := false
	for _, x := range c.Runners {
		if x.Name == name {
			r, found = x, true
		}
	}
	if !found {
		return r, "", refuse("no runner %q in town.yaml", name)
	}
	for _, p := range c.Errors() {
		if strings.HasPrefix(p.Path, "runners") || strings.HasPrefix(p.Path, "connections") {
			return r, "", refuse("town.yaml: %s", p)
		}
	}
	if index < 0 || index >= len(r.ExecutorIDs) {
		return r, "", refuse("runner %s has no executor id %d in town.yaml: run pw config apply", name, index)
	}
	if (r.Where == "docker") != InContainer() {
		return r, "", refuse("runner %s is where: %s in town.yaml but runs %s", name, r.Where,
			map[bool]string{true: "in a container", false: "on the host"}[InContainer()])
	}
	for id := range c.Connections { // a local runner's brokered commands and watch scripts use every connection of the town
		if r.Where != "local" {
			break
		}
		if err := town.ConnectionFiles(dir, id, c.Connections[id]); err != nil {
			return r, "", refuse("connection %s: %v (pw connection add or pw connection login)", id, err)
		}
	}
	return r, r.ExecutorIDs[index], nil
}
