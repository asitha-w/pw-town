package main

// Your session's commands on investigations: pw ask, pw plan submit|ok|stop, pw answer.

import (
	"fmt"
	"net/http"
	"net/url"
	"os"
	"strings"

	"github.com/spf13/cobra"
)

func newPlan() *cobra.Command {
	p := &cobra.Command{Use: "plan", Short: "Give an investigation the plan it waits for, or let the Mayor's next round run"}
	p.AddCommand(&cobra.Command{
		Use:   "submit <inv> <file>",
		Short: "Submit a plan (YAML or JSON) to an investigation waiting for one; after a judge's 'more', the steps to run instead",
		Long: "Checked against the town (profiles, queues, connections and their runners) before anything is sent; a\n" +
			"refused plan says why and nothing changes. When the investigation is not waiting for a plan (or the\n" +
			"plan was already given) it exits 1 and says where the investigation is.",
		Args: cobra.ExactArgs(2),
		RunE: func(cmd *cobra.Command, args []string) error {
			b, err := os.ReadFile(args[1])
			if err != nil {
				return err
			}
			return planText(cmd, args[0], string(b), "plan submitted to "+args[0])
		},
	}, &cobra.Command{
		Use:   "ok <inv>",
		Short: "Run the round the Mayor proposed (autonomy: extension)",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			return planText(cmd, args[0], "ok", "the round runs: "+args[0])
		},
	}, &cobra.Command{
		Use:   "stop <inv>",
		Short: "End an investigation that waits for a plan or for your ok on the Mayor's next round",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			return planText(cmd, args[0], "stop", "stopped: "+args[0])
		},
	})
	return p
}

func planText(cmd *cobra.Command, inv, text, ok string) error {
	return post(cmd, "/v1/investigations/"+url.PathEscape(inv)+"/plan", map[string]string{"text": text}, ok)
}

func newAnswer() *cobra.Command {
	var decide bool
	cmd := &cobra.Command{
		Use:   "answer <inv> <text|file> [--decide]",
		Short: "Write an investigation's answer yourself, or replace the Mayor's; a running investigation ends with it",
		Long: "The answer goes to the investigation and its Thread (state answered) and, as a log line, onto the\n" +
			"knowledge nodes the investigation concerns. --decide also writes it as a decision on those nodes.",
		Args: cobra.ExactArgs(2),
		RunE: func(cmd *cobra.Command, args []string) error {
			text := args[1]
			if b, err := os.ReadFile(text); err == nil {
				text = string(b)
			}
			var out map[string]any
			if err := do(cmd, http.MethodPost, "/v1/investigations/"+url.PathEscape(args[0])+"/answer",
				map[string]any{"text": text, "decide": decide}, &out); err != nil {
				return err
			}
			fmt.Fprintf(cmd.OutOrStdout(), "%s answered; thread %v\n", args[0], out["thread"])
			return nil
		},
	}
	cmd.Flags().BoolVar(&decide, "decide", false, "the answer is a decision, not only a finding")
	return cmd
}

func newAsk() *cobra.Command {
	var nodes string
	cmd := &cobra.Command{
		Use:   `ask "<question>" [--nodes a,b]`,
		Short: "Open a Thread for a question and start an investigation of it; prints the investigation id",
		Long: "A worker's question to the Mayor is pw question, not this. The Thread's title is the question (cut at\n" +
			"120 characters); --nodes names the knowledge nodes it concerns.",
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			body := map[string]any{"title": args[0], "ask": args[0]}
			if nodes != "" {
				body["nodes"] = strings.Split(nodes, ",")
			}
			var t threadRow
			if err := do(cmd, http.MethodPost, "/v1/threads", body, &t); err != nil {
				return err
			}
			inv := ""
			if t.Investigation != nil {
				inv = *t.Investigation
			}
			if t.Note != "" {
				fmt.Fprintf(cmd.OutOrStdout(), "thread %s: %s\n", t.ID, t.Note)
				return nil
			}
			fmt.Fprintf(cmd.OutOrStdout(), "%s\nthread %s; follow it: pw work log %s\n", inv, t.ID, inv)
			return nil
		},
	}
	cmd.Flags().StringVar(&nodes, "nodes", "", "knowledge node ids, comma-separated")
	return cmd
}
