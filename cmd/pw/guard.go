package main

import (
	"fmt"
	"io"
	"os"

	"github.com/spf13/cobra"

	"github.com/asitha-w/pw-town/internal/guard"
)

// newGuardBash is the hook of every agent run (guard.Guard). A worker's run sets PW_WORK, its work
// folder: it may also run local git and use the file tools there. Nothing here records: a command
// that reaches a system goes through pw x, and the broker records it.
func newGuardBash() *cobra.Command {
	return &cobra.Command{
		Use: "guard-bash", Short: "The hook of every agent run", Hidden: true, Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			in, _ := io.ReadAll(io.LimitReader(cmd.InOrStdin(), 4<<20))
			if out := guard.Guard(in, os.Getenv("PW_WORK")); out != nil {
				fmt.Fprintln(cmd.OutOrStdout(), string(out))
			}
			return nil
		},
	}
}
