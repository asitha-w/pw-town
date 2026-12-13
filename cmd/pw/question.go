package main

// A worker's question (pw question).

import (
	"fmt"
	"net/http"
	"strconv"
	"strings"

	"github.com/spf13/cobra"

	"github.com/asitha-w/pw-town/internal/api/client"
)

func newQuestion() *cobra.Command {
	var notes, leave string
	var options []string
	cmd := &cobra.Command{
		Use:   `question "<text>" --notes "<what you have established>" [--option A --option B] [--leave <call>]`,
		Short: "A worker asks: the step parks, the Mayor answers or sends it on to the overseer, and the step continues with the reply (a worker's token)",
		Long: "Ask only when a wrong guess would waste the step, or the answer is a fact only a person has. Put\n" +
			"everything you have established in --notes: the worker that continues starts from them.\n" +
			"After it is recorded, stop: do not call pw result; your token no longer works. A step may ask\n" +
			"hitl.max_questions_per_step questions (2); one more exits 3: answer with what you have.\n\n" +
			"--leave <call>: the broker refused a change (its rule names the call) because this Work's level is\n" +
			"below what a change through that connection counts as. The overseer is asked, yes or no, to let this\n" +
			"Work run exactly that command; the text is why it is needed. No reply is no. The step continues\n" +
			"either way, told which; with yes, run the same command again, unchanged.",
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			var out map[string]string
			err := do(cmd, http.MethodPost, "/v1/runs/self/question",
				map[string]any{"text": args[0], "notes": notes, "options": options, "leave": leave}, &out)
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
	cmd.Flags().StringVar(&leave, "leave", "", "ask leave for the change the broker refused in this call (its id)")
	return cmd
}

func newWait() *cobra.Command {
	var notes, pr, after string
	var gone bool
	cmd := &cobra.Command{
		Use:   `wait (--pull-request <owner>/<repo>#<n> | --gone [--after 6h] | --after 30m) --notes "<what you have established>"`,
		Short: "A citizen waits: its run ends, the Work waits durably, and a fresh agent goes on from the ledger when it happened (a citizen's token)",
		Long: "--pull-request: a pull request this Work opened (pw x printed its URL), until it merges or closes; its merge\n" +
			"item is the overseer's meanwhile. --gone: until the watch no longer prints this Work's finding, at most\n" +
			"--after (follow.tell_after by default). --after alone: a time, 1m to 7d. --notes: what you concluded, ruled\n" +
			"out and would do next, and why: the next agent reads it on the ledger. After it is recorded, stop.",
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			body := map[string]any{"notes": notes, "gone": gone, "after": after}
			if pr != "" {
				repo, num, ok := strings.Cut(pr, "#")
				n, err := strconv.Atoi(num)
				if !ok || err != nil {
					return fmt.Errorf("--pull-request %q: use <owner>/<repo>#<number>", pr)
				}
				body["pull_request"] = map[string]any{"repo": repo, "number": n}
			}
			var out map[string]string
			err := do(cmd, http.MethodPost, "/v1/runs/self/wait", body, &out)
			if e, ok := err.(*client.Error); ok && e.Status == http.StatusConflict {
				return exitErr(ExitStopped, "%s", e.Msg)
			}
			if err != nil {
				return err
			}
			fmt.Fprintln(cmd.OutOrStdout(), out["say"])
			return nil
		},
	}
	cmd.Flags().StringVar(&notes, "notes", "", "what you concluded, ruled out and would do next, and why (required)")
	cmd.Flags().StringVar(&pr, "pull-request", "", "a pull request this Work opened, <owner>/<repo>#<number>")
	cmd.Flags().BoolVar(&gone, "gone", false, "until the watch no longer prints this Work's finding")
	cmd.Flags().StringVar(&after, "after", "", "a time to wait (30m, 6h, 2d), or the bound of --gone")
	return cmd
}
