// Command pw is the one binary of pw-town: the overseer's CLI, the core, the runners and the
// Doctor all start from it.
package main

import (
	"fmt"
	_ "time/tzdata" // the core runs in a slim image: it carries the zones itself

	"github.com/spf13/cobra"
)

// Set at build time with -ldflags "-X main.version=... -X main.commit=... -X main.date=...".
var (
	version = "dev"
	commit  = "none"
	date    = "unknown"
)

func main() {
	err := newRoot().Execute()
	if err != nil {
		Exit(exitCode(err), err.Error())
	}
}

func newRoot() *cobra.Command {
	root := &cobra.Command{
		Use:           "pw",
		Short:         "pw-town: a small town of agents that does platform legwork for one engineer",
		SilenceUsage:  true,
		SilenceErrors: true,
	}
	root.AddGroup(&cobra.Group{ID: "daily", Title: "Every day:"}, &cobra.Group{ID: "defs", Title: "Watches, jobs and roles:"},
		&cobra.Group{ID: "town", Title: "The town itself:"})
	for _, c := range []*cobra.Command{newNow(), newInbox(), newAsk(), newReply(), newShow(), newSay(), newAgain(), newEnd(), newStop(), newStart(), newKnow()} {
		c.GroupID = "daily"
		root.AddCommand(c)
	}
	for _, c := range append([]*cobra.Command{newDefine(), newList()}, newDefVerbs()...) {
		c.GroupID = "defs"
		root.AddCommand(c)
	}
	for _, c := range []*cobra.Command{newInit(), newUp(), newDown(), newDoctor(), newConfig(), newConnection(), newSecret(), newX(), newClear(),
		newVersion(), newSkill()} {
		c.GroupID = "town"
		root.AddCommand(c)
	}
	// what agents and the town's own processes run: working, not shown
	for _, c := range []*cobra.Command{newResult(), newQuestion(), newWait(), newGuardBash(), newCore(), newRunner()} {
		c.Hidden = true
		root.AddCommand(c)
	}
	root.SetHelpCommandGroupID("town")
	root.SetCompletionCommandGroupID("town")
	return root
}

func newVersion() *cobra.Command {
	return &cobra.Command{
		Use:   "version",
		Short: "Print the version, commit and build date of this pw",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			fmt.Fprintf(cmd.OutOrStdout(), "pw %s (commit %s, built %s)\n", version, commit, date)
			return nil
		},
	}
}
