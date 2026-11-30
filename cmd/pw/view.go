package main

import (
	"fmt"

	"github.com/spf13/cobra"
)

func newView() *cobra.Command {
	return &cobra.Command{
		Use:   "view",
		Short: "Print the address of the town's page (read only, on 127.0.0.1, no login)",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			c, err := coreClient()
			if err != nil {
				return err
			}
			fmt.Fprintf(cmd.OutOrStdout(), "%s/\n", c.URL)
			return nil
		},
	}
}
