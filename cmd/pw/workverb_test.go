package main

import (
	"testing"

	"github.com/spf13/cobra"
)

// pw say, pw again and pw end take the arguments their usage names, no more: the verb itself is
// not one (it was counted, and each refused its own usage).
func TestWorkVerbsTakeTheirUsage(t *testing.T) {
	for _, c := range []struct {
		cmd  *cobra.Command
		args []string
	}{{newSay(), []string{"work-1", "words"}}, {newAgain(), []string{"work-1", "what was wrong"}}, {newEnd(), []string{"work-1"}}} {
		if err := c.cmd.ValidateArgs(c.args); err != nil {
			t.Errorf("pw %s %v: %v", c.cmd.Name(), c.args, err)
		}
		if err := c.cmd.ValidateArgs(append(c.args, "extra")); err == nil {
			t.Errorf("pw %s took an extra argument", c.cmd.Name())
		}
	}
}
