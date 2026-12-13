package main

import (
	"fmt"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/asitha-w/pw-town/internal/api/client"
)

func newX() *cobra.Command {
	var connection, reason, wait string
	var timeout time.Duration
	cmd := &cobra.Command{
		Use:   "x [--connection name] [--reason \"...\"] [--timeout 60s] <tool> <args...> | x --wait <call>",
		Short: "Ask the town's broker to run one command as a connection, and record it",
		Long: "Ask the town's broker to run one command (kubectl, az, gh, gcx; git through a gh connection) as a connection: the\n" +
			"core checks it (a worker may use only the connections its step holds), records it and has the runner that holds\n" +
			"the connection run it with that login, no shell. A command a connection's never list names is not run. Prints\n" +
			"the command's output and the call id, and exits with its code: 4 when it was refused, 5 when it still runs after\n" +
			"25 s (pick it up with pw x --wait <call>). A worker runs it from inside its work folder; files it names must be there.",
		Example: "  pw x kubectl get pods -A\n  pw x --connection kube-dev --reason \"why web restarts\" kubectl logs deploy/web -n shop --since 1h\n" +
			"  pw x --connection gh git push origin fix-probe\n  pw x --wait call-01jf3k2m9x",
		Args: func(cmd *cobra.Command, args []string) error {
			if wait != "" {
				return cobra.NoArgs(cmd, args)
			}
			return cobra.MinimumNArgs(2)(cmd, args)
		},
		RunE: func(cmd *cobra.Command, args []string) error {
			var c client.Call
			if wait != "" {
				if err := do(cmd, http.MethodGet, "/v1/calls/"+url.PathEscape(wait), nil, &c); err != nil {
					return err
				}
			} else {
				folder := ""
				if w := os.Getenv("PW_WORK"); w != "" {
					cwd, _ := os.Getwd()
					rel, err := filepath.Rel(w, cwd)
					if err != nil || rel == ".." || strings.HasPrefix(rel, "../") {
						return exitErr(ExitError, "run pw x from inside your work folder %s", w)
					}
					folder = rel
				}
				ask := client.Call{Connection: connection, Tool: args[0], Argv: args[1:], Reason: reason, Folder: folder,
					TimeoutS: int(timeout / time.Second)}
				if err := do(cmd, http.MethodPost, "/v1/calls", ask, &c); err != nil {
					return err
				}
			}
			switch c.State {
			case "refused":
				return exitErr(ExitStopped, "not run: %s (%s)", c.Rule, c.ID)
			case "running":
				return exitErr(ExitRunning, "still running%s: pw x --wait %s", map[bool]string{true: " (" + c.Rule + ")"}[c.Rule != ""], c.ID)
			case "lost":
				return exitErr(ExitError, "lost: %s (%s)", c.Rule, c.ID)
			}
			fmt.Fprint(cmd.OutOrStdout(), c.Stdout)
			fmt.Fprint(cmd.ErrOrStderr(), c.Stderr)
			fmt.Fprintf(cmd.ErrOrStderr(), "(%s)\n", c.ID)
			if c.ExitCode != nil && *c.ExitCode != 0 {
				return exitErr(*c.ExitCode, "")
			}
			return nil
		},
	}
	cmd.Flags().SetInterspersed(false) // flags after the tool belong to the tool
	cmd.Flags().StringVar(&connection, "connection", "", "the connection to use when you hold more than one for the tool")
	cmd.Flags().StringVar(&reason, "reason", "", "why: recorded with the call")
	cmd.Flags().DurationVar(&timeout, "timeout", 60*time.Second, "how long the command may run (at most 10m)")
	cmd.Flags().StringVar(&wait, "wait", "", "wait again for a call that was still running")
	return cmd
}
