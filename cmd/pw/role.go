package main

import (
	"fmt"
	"net/http"
	"os"
	"strings"

	"github.com/spf13/cobra"

	"github.com/asitha-w/pw-town/internal/town"
)

// newRole is pw role: the kinds of worker the overseer has described. The Mayor gives each agent
// step one; a watch names one for its responder.
func newRole() *cobra.Command {
	role := &cobra.Command{Use: "role", Short: "Roles: the kinds of worker you have described (list, show, set, retire)"}
	list := func(cmd *cobra.Command, name string) error {
		var rs []town.Role
		if err := do(cmd, http.MethodGet, "/v1/roles", nil, &rs); err != nil {
			return err
		}
		for _, r := range rs {
			switch {
			case name == "":
				fmt.Fprintf(cmd.OutOrStdout(), "%-4s %-20s v%d  %s\n", r.Short, r.Name, r.Version, r.About)
			case name == r.Name:
				fmt.Fprintf(cmd.OutOrStdout(), "# pw-role: %s\n# about: %s\n", r.Name, r.About)
				if len(r.Connections) > 0 {
					fmt.Fprintf(cmd.OutOrStdout(), "# connections: %s\n", strings.Join(r.Connections, ", "))
				}
				if r.Model != "" {
					fmt.Fprintf(cmd.OutOrStdout(), "# model: %s\n", r.Model)
				}
				if r.Quiet {
					fmt.Fprintln(cmd.OutOrStdout(), "# quiet: true")
				}
				fmt.Fprintln(cmd.OutOrStdout(), r.Body)
				return nil
			}
		}
		if name != "" {
			return exitErr(ExitError, "no role %s", name)
		}
		return nil
	}
	role.AddCommand(
		&cobra.Command{Use: "list", Short: "The live roles", Args: cobra.NoArgs,
			RunE: func(cmd *cobra.Command, _ []string) error { return list(cmd, "") }},
		&cobra.Command{Use: "show <name>", Short: "A role as its file: header and instructions", Args: cobra.ExactArgs(1),
			RunE: func(cmd *cobra.Command, args []string) error { return list(cmd, args[0]) }},
		&cobra.Command{Use: "set <file>", Short: "Store a role file as the role's next version, live at once",
			Long: "A role file starts with `# pw-role: <name>` and `# about: <one line the Mayor picks it by>`, optionally\n" +
				"`# connections: gh, kube-dev` (the connections a step with this role uses) and `# model: opus`, then the instructions in\n" +
				"your words. pw role show <name> prints one in this form: save it, edit it, set it.",
			Args: cobra.ExactArgs(1),
			RunE: func(cmd *cobra.Command, args []string) error {
				body, err := os.ReadFile(args[0])
				if err != nil {
					return err
				}
				var rs []town.Role
				if err := do(cmd, http.MethodPut, "/v1/roles", map[string]string{"body": string(body)}, &rs); err != nil {
					return err
				}
				r, _ := town.ParseRole(string(body), &town.Config{})
				for _, x := range rs {
					if x.Name == r.Name {
						fmt.Fprintf(cmd.OutOrStdout(), "role %s is at version %d (%s)\n", x.Name, x.Version, x.Short)
					}
				}
				return nil
			}},
		&cobra.Command{Use: "retire <name>", Short: "Retire a role: no new step may name it", Args: cobra.ExactArgs(1),
			RunE: func(cmd *cobra.Command, args []string) error {
				if err := do(cmd, http.MethodDelete, "/v1/roles/"+args[0], nil, nil); err != nil {
					return err
				}
				fmt.Fprintf(cmd.OutOrStdout(), "role %s is retired\n", args[0])
				return nil
			}},
	)
	return role
}
