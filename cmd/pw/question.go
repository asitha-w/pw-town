package main

// A worker's question (pw question).

import (
	"fmt"
	"net/http"

	"github.com/spf13/cobra"

	"github.com/asitha-w/pw-town/internal/api/client"
)

func newQuestion() *cobra.Command {
	var notes string
	var options []string
	cmd := &cobra.Command{
		Use:   `question "<text>" --notes "<what you have established>" [--option A --option B]`,
		Short: "A worker asks: the step parks, the Mayor answers or sends it on to the overseer, and the step continues with the reply (a worker's token)",
		Long: "Ask only when a wrong guess would waste the step, or the answer is a fact only a person has. Put\n" +
			"everything you have established in --notes: the worker that continues starts from them.\n" +
			"After it is recorded, stop: do not call pw result; your token no longer works. A step may ask\n" +
			"hitl.max_questions_per_step questions (2); one more exits 3: answer with what you have.",
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			var out map[string]string
			err := do(cmd, http.MethodPost, "/v1/runs/self/question",
				map[string]any{"text": args[0], "notes": notes, "options": options}, &out)
			if e, ok := err.(*client.Error); ok {
				code := map[int]int{http.StatusTooManyRequests: ExitLimit, http.StatusConflict: ExitStopped}[e.Status]
				return exitErr(max(code, ExitError), "%s", e.Msg)
			}
			if err != nil {
				return err
			}
			fmt.Fprintln(cmd.OutOrStdout(), out["say"])
			return nil
		},
	}
	cmd.Flags().StringVar(&notes, "notes", "", "what you have established so far (required)")
	cmd.Flags().StringArrayVar(&options, "option", nil, "a possible answer; repeat for each")
	return cmd
}
