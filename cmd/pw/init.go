package main

import (
	"fmt"
	"os"
	"path/filepath"

	"github.com/spf13/cobra"
	"golang.org/x/term"

	"github.com/asitha-w/pw-town/internal/town"
)

func newInit() *cobra.Command {
	var o town.InitOptions
	cmd := &cobra.Command{
		Use:   "init",
		Short: "Make the current folder a town: town.yaml, its secrets and the /pw skill; finds your logins",
		Long: "Make the current folder a town. Writes town.yaml with a Docker runner for the Mayor and the workers\n" +
			"and a local runner for brokered commands, watch scripts and the Doctor, and .pw/ (mode 700) with the town's secrets.\n" +
			"Looks for kubectl contexts, az subscriptions and a gh login and proposes a connection for each\n" +
			"(commented out in town.yaml). Writes the /pw skill into .claude/skills/pw/. Refuses a folder that\n" +
			"already has town.yaml.",
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			c, d, err := town.Init(".", o)
			if err != nil {
				return err
			}
			w := cmd.OutOrStdout()
			fmt.Fprintf(w, "Town %s (%s) is set up here.\n", c.Name, c.ID)
			for _, p := range d.Proposals() {
				fmt.Fprintf(w, "  found: %s  ->  pw connection add %s\n", p.What, p.Name)
			}
			if _, err := town.ReadSecret(".", town.SecretClaude); err != nil {
				if term.IsTerminal(int(os.Stdin.Fd())) {
					if err := askClaudeToken(cmd); err != nil {
						return err
					}
				} else {
					fmt.Fprintln(w, "Next, in your terminal: ! pw secret claude   (paste the token from `claude setup-token`)")
				}
			}
			fmt.Fprintln(w, "Then: pw connection add <name> for each login above, and pw up to start the town.")
			return nil
		},
	}
	cmd.Flags().StringVar(&o.Name, "name", "", "the town's name (default: the folder's name)")
	cmd.Flags().BoolVar(&o.NoDiscover, "no-discover", false, "do not look for kubectl, az and gh logins")
	return cmd
}

func newSkill() *cobra.Command {
	sk := &cobra.Command{Use: "skill", Short: "The /pw skill: your Claude Code session as the town's front desk"}
	sk.AddCommand(&cobra.Command{
		Use:   "install",
		Short: "Write the /pw skill to ~/.claude/skills/pw/, so /pw works in any folder, before a town exists",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			home, err := os.UserHomeDir()
			if err != nil {
				return err
			}
			if err := town.WriteSkill(filepath.Join(home, ".claude"), false); err != nil {
				return err
			}
			fmt.Fprintln(cmd.OutOrStdout(), "Installed ~/.claude/skills/pw/SKILL.md: type /pw in Claude Code in any folder.")
			return nil
		},
	})
	return sk
}

func newSecret() *cobra.Command {
	sec := &cobra.Command{Use: "secret", Short: "Secrets the town holds"}
	var from string
	claude := &cobra.Command{
		Use:   "claude [--from <town folder>]",
		Short: "Store the Claude long-lived token the town's agents use: typed (from `claude setup-token`), or the one another town has",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if from != "" {
				dir, err := town.Find(".")
				if err != nil {
					return err
				}
				tok, err := town.ReadSecret(from, town.SecretClaude)
				if err != nil || len(tok) < 20 {
					return exitErr(ExitError, "no Claude token in %s", from)
				}
				if err := town.SaveClaudeToken(dir, tok); err != nil {
					return err
				}
				fmt.Fprintf(cmd.OutOrStdout(), "Copied the Claude token of %s into this town.\n", from)
				return nil
			}
			if !term.IsTerminal(int(os.Stdin.Fd())) {
				return exitErr(ExitRefused, "this needs a terminal: the token is typed, not passed (or: pw secret claude --from <town folder>)")
			}
			return askClaudeToken(cmd)
		},
	}
	claude.Flags().StringVar(&from, "from", "", "copy the token another town on this machine holds")
	sec.AddCommand(claude)
	return sec
}

func askClaudeToken(cmd *cobra.Command) error {
	dir, err := town.Find(".")
	if err != nil {
		return err
	}
	fmt.Fprint(cmd.OutOrStdout(), "Paste the Claude token from `claude setup-token` (not shown): ")
	b, err := term.ReadPassword(int(os.Stdin.Fd()))
	fmt.Fprintln(cmd.OutOrStdout())
	if err != nil || len(b) < 20 {
		return exitErr(ExitError, "no token read")
	}
	if err := town.SaveClaudeToken(dir, string(b)); err != nil {
		return err
	}
	fmt.Fprintln(cmd.OutOrStdout(), "Stored in .pw/secrets/claude/token (mode 600).")
	return nil
}
