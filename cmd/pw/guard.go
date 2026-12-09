package main

import (
	"encoding/json"
	"fmt"
	"io"
	"os"

	"github.com/spf13/cobra"

	"github.com/asitha-w/pw-town/internal/api/client"
	"github.com/asitha-w/pw-town/internal/guard"
)

// newGuardBash is the hook of every agent run. A Mayor (and a worker in a container) may run one
// plain pw command and nothing else. A worker with the overseer's shell (PW_NEVER is set: the
// never lists of the town's connections) may run anything but those; each Bash command is recorded with
// the core, and the worker is told its call id to cite as evidence.
func newGuardBash() *cobra.Command {
	return &cobra.Command{
		Use: "guard-bash", Short: "The hook of every agent run", Hidden: true, Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			in, _ := io.ReadAll(io.LimitReader(cmd.InOrStdin(), 4<<20))
			var never []string
			if json.Unmarshal([]byte(os.Getenv("PW_NEVER")), &never) != nil {
				if out := guard.Guard(in); out != nil {
					fmt.Fprintln(cmd.OutOrStdout(), string(out))
				}
				return nil
			}
			var h struct {
				Event string `json:"hook_event_name"`
				Tool  string `json:"tool_name"`
				Input struct {
					Command string `json:"command"`
				} `json:"tool_input"`
				Response struct {
					Stdout string `json:"stdout"`
					Stderr string `json:"stderr"`
				} `json:"tool_response"`
			}
			if json.Unmarshal(in, &h) != nil {
				// the event is unknown too: refuse, as GuardShell does for input it cannot read
				out, _ := guard.GuardShell(in, never)
				fmt.Fprintln(cmd.OutOrStdout(), string(out))
				return nil
			}
			if h.Tool != "Bash" {
				return nil
			}
			ran := client.RanCommand{ID: NewCallID(), Command: h.Input.Command, Stdout: h.Response.Stdout + h.Response.Stderr}
			var out []byte
			if h.Event == "PreToolUse" {
				if out, ran.Never = guard.GuardShell(in, never); out == nil {
					return nil // it runs; PostToolUse records it with its output
				}
			} else {
				out, _ = json.Marshal(map[string]any{"hookSpecificOutput": map[string]any{"hookEventName": "PostToolUse",
					"additionalContext": "(" + ran.ID + ")"}})
			}
			if c, err := coreClient(); err == nil {
				if _, err := c.Do(cmd.Context(), "POST", "/v1/calls/record", ran, nil); err != nil && h.Event != "PreToolUse" {
					return nil // unrecorded: no call id to cite
				}
			}
			fmt.Fprintln(cmd.OutOrStdout(), string(out))
			return nil
		},
	}
}
