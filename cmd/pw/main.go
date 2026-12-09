// Command pw is the one binary of pw-town: the overseer's CLI, the core, the runners and the
// Doctor all start from it.
package main

import (
	"fmt"
	"net/http"
	"os"
	"regexp"
	"strings"
	_ "time/tzdata" // the core runs in a slim image: it carries the zones itself

	"github.com/asitha-w/pw-town/internal/api/client"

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
	if cl != nil {
		cl.PrintMessages(os.Stdout) // after the command's own output
	}
	if err != nil {
		Exit(exitCode(err), err.Error())
	}
}

func newRoot() *cobra.Command {
	root := &cobra.Command{
		Use:               "pw",
		Short:             "pw-town: a small town of agents that does platform legwork for one engineer",
		SilenceUsage:      true,
		SilenceErrors:     true,
		PersistentPreRunE: shortArgs,
	}
	root.AddCommand(
		// set up and run the town
		newInit(), newSkill(), newSecret(), newConnection(), newConfig(), newUp(), newDown(), newDoctor(), newStop(), newStart(), newClear(),
		// see it
		newStatus(), newNow(), newView(), newInbox(), newThreads(), newThread(), newThemes(), newWork(), newKnow(), newID(), newRole(),
		// work it
		newAsk(), newReply(), newPlan(), newAnswer(), newX(), newWatch(), newJob(),
		// what agents and the town's own processes run
		newResult(), newQuestion(), newGuardBash(), newCore(), newRunner(), newVersion())
	return root
}

var shortArg = regexp.MustCompile(`^[AIJNPRWaijnprw][0-9]+$`) // not C or H: a connection and a health report carry theirs as their id

// shortArgs lets the commands that name a watch, a role, a job, an investigation, a task or an inbox
// item take its short id (W3, P2, J1, I4, A12, N7): each such argument is replaced by what it stands
// for before the command runs. Commands that carry free text or a tool's own arguments (x, ask, know, ...) are left
// alone; reply takes one for its item, never in its text.
func shortArgs(cmd *cobra.Command, args []string) error {
	top := cmd
	for top.Parent() != nil && top.Parent().Parent() != nil {
		top = top.Parent()
	}
	if !strings.Contains(" plan work watch job role answer inbox reply ", " "+top.Name()+" ") {
		return nil
	}
	for i, a := range args {
		if !shortArg.MatchString(a) || top.Name() == "reply" && i > 0 {
			continue
		}
		var x client.ShortID
		if err := do(cmd, http.MethodGet, "/v1/short/"+a, nil, &x); err != nil {
			return err
		}
		args[i] = x.Ref
	}
	return nil
}

func newID() *cobra.Command {
	return &cobra.Command{
		Use:   "id <short id>",
		Short: "What a short id stands for: A12 an agent's task, R7 a watch run, W3 a watch, P2 a role, J1 a job, I4 an investigation, N7 an inbox item, C3 a connection's agreement",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			var x client.ShortID
			if err := do(cmd, http.MethodGet, "/v1/short/"+args[0], nil, &x); err != nil {
				return err
			}
			fmt.Fprintf(cmd.OutOrStdout(), "%s is %s %s\n", x.Short, x.Kind, x.Ref)
			return nil
		},
	}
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
