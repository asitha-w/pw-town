package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/asitha-w/pw-town/internal/api/client"
)

func ago(t time.Time) string { return time.Since(t).Round(time.Second).String() }

func newAsk() *cobra.Command {
	var nodes string
	var citizen bool
	cmd := &cobra.Command{
		Use:   `ask "<question>" [--nodes a,b] [--citizen]`,
		Short: "Start a Work on a question; prints its id (the same question while its Work runs is that Work)",
		Long: "A worker's question to the overseer is pw question, not this. --nodes names the knowledge nodes it concerns.\n" +
			"--citizen runs the Work as a citizen: one agent that decides its next move from what it sees, waits, and is woken\n" +
			"fresh from the Work's ledger (docs/design/citizens.md), instead of the Mayor's plan and its workers.",
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			body := map[string]any{"ask": args[0], "citizen": citizen}
			if nodes != "" {
				body["nodes"] = strings.Split(nodes, ",")
			}
			var x client.Work
			if err := do(cmd, http.MethodPost, "/v1/work", body, &x); err != nil {
				return err
			}
			fmt.Fprintf(cmd.OutOrStdout(), "%s\nfollow it: pw show %s; its questions: pw inbox\n", x.ID, x.ID)
			return nil
		},
	}
	cmd.Flags().StringVar(&nodes, "nodes", "", "knowledge node ids, comma-separated")
	cmd.Flags().BoolVar(&citizen, "citizen", false, "run it as a citizen, not a planned Work")
	return cmd
}

func newInbox() *cobra.Command {
	var asJSON bool
	cmd := &cobra.Command{
		Use: "inbox [--json]", Short: "What waits for you: each open question, its item and the replies it takes", Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			var ws []client.Wait
			if err := do(cmd, http.MethodGet, "/v1/inbox", nil, &ws); err != nil {
				return err
			}
			out := cmd.OutOrStdout()
			if asJSON {
				return json.NewEncoder(out).Encode(ws)
			}
			if len(ws) == 0 {
				fmt.Fprintln(out, "nothing waits for you")
			}
			for _, w := range ws {
				opts := "any text"
				if len(w.Options) > 0 {
					opts = strings.Join(w.Options, " | ")
				}
				fmt.Fprintf(out, "%s · %s · %s ago · reply: %s\n  %s\n", w.Item, w.Work, ago(w.Since), opts, strings.ReplaceAll(w.Question, "\n", "\n  "))
			}
			return nil
		},
	}
	cmd.Flags().BoolVar(&asJSON, "json", false, "print JSON")
	return cmd
}

func newReply() *cobra.Command {
	return &cobra.Command{
		Use: "reply <item> \"<text>\"", Short: "Answer an open wait in the inbox (one of its options, when it has them)",
		Args: cobra.ExactArgs(2),
		RunE: func(cmd *cobra.Command, args []string) error {
			return post(cmd, "/v1/inbox/"+url.PathEscape(args[0])+"/reply", map[string]string{"text": args[1]}, "replied to "+args[0])
		},
	}
}
