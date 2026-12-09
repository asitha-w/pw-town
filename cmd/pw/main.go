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
		PersistentPreRunE: idArgs,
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

var idArg = regexp.MustCompile(`(?i)^(watch|role|job|investigation|run|item)-[0-9]+$`) // not connection: a connection's id is its key

// idArgs lets the commands that name a watch, a role, a job, an investigation, a task or an inbox
// item take its id (watch-3, role-2, job-1, investigation-4, run-12, item-7): each such argument is
// replaced by what it names before the command runs. Commands that carry free text or a tool's own arguments (x, ask, know, ...) are left
// alone; reply takes one for its item, never in its text.
func idArgs(cmd *cobra.Command, args []string) error {
	top := cmd
	for top.Parent() != nil && top.Parent().Parent() != nil {
		top = top.Parent()
	}
	if !strings.Contains(" plan work watch job role answer inbox reply ", " "+top.Name()+" ") {
		return nil
	}
	for i, a := range args {
		if !idArg.MatchString(a) || top.Name() == "reply" && i > 0 {
			continue
		}
		var x client.IDRef
		if err := do(cmd, http.MethodGet, "/v1/id/"+a, nil, &x); err != nil {
			return err
		}
		args[i] = x.Ref
	}
	return nil
}

func newID() *cobra.Command {
	return &cobra.Command{
		Use:   "id <id>",
		Short: "What an id names: run-12 an agent's task or a watch run, watch-3 a watch, role-2 a role, job-1 a job, investigation-4 an investigation, item-7 an inbox item, connection-3 a connection's agreement",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			var x client.IDRef
			if err := do(cmd, http.MethodGet, "/v1/id/"+args[0], nil, &x); err != nil {
				return err
			}
			fmt.Fprintf(cmd.OutOrStdout(), "%s is %s %s\n", x.ID, x.Kind, x.Ref)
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
