package main

import (
	"encoding/json"
	"fmt"
	"os"

	"github.com/spf13/cobra"

	"github.com/asitha-w/pw-town/internal/api/client"
)

func newKnowDump() *cobra.Command {
	var asJSON bool
	cmd := &cobra.Command{
		Use:   "dump <file>",
		Short: "Write the town's whole knowledge (types, nodes, entries, edges) to a file",
		Long: "The file is in the format of pg_dump --data-only --schema=knowledge (its COPY blocks), so pw know\n" +
			"load reads it and a pg_dump of any town's database alike. Embeddings are left out: a loaded node\n" +
			"has none, and pw know find finds it by its words.",
		Example: "  pw know dump knowledge.sql",
		Args:    cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			c, err := coreClient()
			if err != nil {
				return err
			}
			b, err := c.Raw(cmd.Context(), "/v1/know/dump")
			if err != nil {
				return err
			}
			if err := os.WriteFile(args[0], b, 0o600); err != nil {
				return err
			}
			if asJSON {
				return json.NewEncoder(cmd.OutOrStdout()).Encode(map[string]any{"file": args[0], "bytes": len(b)})
			}
			fmt.Fprintf(cmd.OutOrStdout(), "dump: %d bytes to %s\n", len(b), args[0])
			return nil
		},
	}
	cmd.Flags().BoolVar(&asJSON, "json", false, "print the file and its size as JSON")
	return cmd
}

func newKnowLoad() *cobra.Command {
	var replace, asJSON bool
	cmd := &cobra.Command{
		Use:   "load <file>",
		Short: "Load a knowledge dump (pw know dump's, or pg_dump's of the knowledge schema) into the town",
		Long: "One transaction: the types the town lacks, every node, the entries whose idempotency key the town\n" +
			"has not stored, and the edges. A node the town already has is refused, and nothing is written,\n" +
			"unless --replace: then the file's node, with its entries and edges, takes its place.",
		Example: "  pw know load knowledge.sql\n  pg_dump --data-only --schema=knowledge \"$OLD_DATABASE_URL\" > knowledge.sql && pw know load knowledge.sql",
		Args:    cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			b, err := os.ReadFile(args[0])
			if err != nil {
				return err
			}
			c, err := coreClient()
			if err != nil {
				return err
			}
			var out client.KnowLoad
			if _, err := c.Do(cmd.Context(), "POST", "/v1/know/load", map[string]any{"file": string(b), "replace": replace}, &out); err != nil {
				return err
			}
			if asJSON {
				return json.NewEncoder(cmd.OutOrStdout()).Encode(out)
			}
			fmt.Fprintf(cmd.OutOrStdout(), "load: %d node(s) (%d replaced), %d entr(ies), %d edge(s), %d type(s) added\n",
				out.Nodes, out.Replaced, out.Entries, out.Edges, out.Types)
			return nil
		},
	}
	cmd.Flags().BoolVar(&replace, "replace", false, "overwrite the nodes the town already has")
	cmd.Flags().BoolVar(&asJSON, "json", false, "print the counts as JSON")
	return cmd
}
