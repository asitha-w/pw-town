package main

import (
	"crypto/rand"
	"fmt"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/asitha-w/pw-town/internal/api/client"
	"github.com/asitha-w/pw-town/internal/guard"
	"github.com/asitha-w/pw-town/internal/runner"
	"github.com/asitha-w/pw-town/internal/town"
)

// NewCallID is call-<ulid-like>: time-ordered, 26 base32 characters.
func NewCallID() string {
	const alphabet = "0123456789abcdefghjkmnpqrstvwxyz"
	ms := uint64(time.Now().UnixMilli())
	b := make([]byte, 26)
	for i := 9; i >= 0; i-- {
		b[i] = alphabet[ms&31]
		ms >>= 5
	}
	r := make([]byte, 16)
	rand.Read(r)
	for i := 10; i < 26; i++ {
		b[i] = alphabet[int(r[i-10])%32]
	}
	return "call-" + string(b)
}

func newX() *cobra.Command {
	var connection, reason string
	var timeout time.Duration
	cmd := &cobra.Command{
		Use:   "x [--connection name] [--reason \"...\"] <tool> <args...>",
		Short: "Run one command on this machine as a connection of the town, and record it",
		Long: "Run one command (kubectl, az, gh, gcx) with the town's connection for that tool: the connection's login, its context\n" +
			"added. A command a connection's never list names is not run. The call is recorded with the town. Prints the\n" +
			"command's output and exits with its code; exit 4 when the never list stopped it.",
		Example: "  pw x kubectl get pods -A\n  pw x --connection kube-dev --reason \"why web restarts\" kubectl logs deploy/web -n shop --since 1h",
		Args:    cobra.MinimumNArgs(2),
		RunE: func(cmd *cobra.Command, args []string) error {
			dir, cfg, err := loadTown()
			if err != nil {
				return err
			}
			c, err := runAs(cmd, dir, cfg, connection, args, reason, timeout)
			if err != nil {
				return err
			}
			fmt.Fprint(cmd.OutOrStdout(), c.Stdout)
			if c.Decision == "refused" {
				return exitErr(ExitStopped, "not run: %s (%s)", c.Rule, c.ID)
			}
			fmt.Fprint(cmd.ErrOrStderr(), c.Stderr)
			fmt.Fprintf(cmd.ErrOrStderr(), "(%s)\n", c.ID)
			if *c.ExitCode != 0 {
				return exitErr(*c.ExitCode, "")
			}
			return nil
		},
	}
	cmd.Flags().SetInterspersed(false) // flags after the tool belong to the tool
	cmd.Flags().StringVar(&connection, "connection", "", "the connection to use when the town has more than one for the tool")
	cmd.Flags().StringVar(&reason, "reason", "", "why: recorded with the call")
	cmd.Flags().DurationVar(&timeout, "timeout", 60*time.Second, "how long the command may run")
	return cmd
}

// runAs runs argv (the tool first) as a connection of the town on this machine, unless a never list
// names it, and records the call with the core. connection "" is the town's only connection for the tool.
func runAs(cmd *cobra.Command, dir string, cfg *town.Config, connection string, argv []string, reason string, timeout time.Duration) (client.Call, error) {
	var never, found []string
	for name, cn := range cfg.Connections {
		_, n := cn.Terms()
		never = append(never, n...)
		if cn.Tool == argv[0] {
			found = append(found, name)
		}
	}
	switch {
	case connection == "" && len(found) == 1:
		connection = found[0]
	case connection == "" && len(found) > 1:
		return client.Call{}, exitErr(ExitError, "more than one %s connection (%s): pass --connection", argv[0], strings.Join(found, ", "))
	case cfg.Connections[connection].Tool != argv[0]:
		return client.Call{}, exitErr(ExitError, "the town has no %s connection %s (pw list connection)", argv[0], connection)
	}
	c := client.Call{ID: NewCallID(), Connection: connection, Tool: argv[0], Argv: argv[1:], Reason: reason}
	ran := client.RanCommand{ID: c.ID, Command: strings.Join(argv, " "), Connection: connection, Reason: reason}
	if ran.Never = guard.Breaks(ran.Command, never); ran.Never != "" {
		c.Decision, c.Rule = "refused", fmt.Sprintf("%q is on a connection's never list", ran.Never)
	} else {
		runner.Local(cmd.Context(), dir, cfg, &c, timeout)
		ran.Stdout, ran.Stderr, ran.ExitCode = c.Stdout, c.Stderr, c.ExitCode
	}
	if cl, err := coreClient(); err == nil {
		cl.Do(cmd.Context(), "POST", "/v1/calls/record", ran, nil) // the town may be down: the command still ran
	}
	return c, nil
}
