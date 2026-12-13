package main

import (
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"

	"github.com/spf13/cobra"

	"github.com/asitha-w/pw-town/internal/api/client"
	"github.com/asitha-w/pw-town/internal/town"
)

// loadTown finds the town folder and loads town.yaml.
func loadTown() (string, *town.Config, error) {
	dir, err := town.Find(".")
	if err != nil {
		return "", nil, err
	}
	c, err := town.Load(dir)
	if err != nil {
		return "", nil, err
	}
	return dir, c, nil
}

func newConfig() *cobra.Command {
	cfg := &cobra.Command{Use: "config", Short: "Shape the town: read, edit, check and apply town.yaml"}
	cfg.AddCommand(&cobra.Command{
		Use: "get [path]", Short: "Print town.yaml, or the value at a dotted path (runners.workers.count)",
		Args: cobra.MaximumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			_, c, err := loadTown()
			if err != nil {
				return err
			}
			v, err := c.Get(strings.Join(args, ""))
			if err != nil {
				return err
			}
			fmt.Fprint(cmd.OutOrStdout(), v)
			return nil
		},
	}, &cobra.Command{
		Use: "set <path> <value>", Short: "Set a value in town.yaml (YAML: 3, [a, b], {k: v}; null removes); checked before it is written",
		Example: "  pw config set runners.workers.count 2\n  pw config set limits.town_day_usd 10\n  pw config set levels.finish_after 5",
		Args:    cobra.ExactArgs(2),
		RunE: func(cmd *cobra.Command, args []string) error {
			dir, c, err := loadTown()
			if err != nil {
				return err
			}
			n, err := c.Set(args[0], args[1])
			if err != nil {
				return err
			}
			return saveAndReport(cmd, dir, n)
		},
	}, newAddRunner(), &cobra.Command{
		Use: "validate", Short: "Check town.yaml: errors and warnings", Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			_, c, err := loadTown()
			if err != nil {
				return err
			}
			ps := c.Validate()
			for _, p := range ps {
				fmt.Fprintln(cmd.OutOrStdout(), p)
			}
			if len(c.Errors()) > 0 {
				return exitErr(ExitError, "town.yaml has %d error(s)", len(c.Errors()))
			}
			fmt.Fprintln(cmd.OutOrStdout(), "town.yaml is valid")
			return nil
		},
	}, &cobra.Command{
		Use: "diff", Short: "What changed in town.yaml since the last pw config apply", Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			dir, c, err := loadTown()
			if err != nil {
				return err
			}
			old, _ := os.ReadFile(filepath.Join(dir, town.Applied))
			cur, _ := c.Marshal()
			for _, l := range town.Diff(string(old), string(cur)) {
				fmt.Fprintln(cmd.OutOrStdout(), l)
			}
			return nil
		},
	}, newApply(), newRestartRunner(), newRunnerToken(), newRevokeRunner())
	return cfg
}

// saveAndReport writes town.yaml and prints what validation says.
func saveAndReport(cmd *cobra.Command, dir string, c *town.Config) error {
	w := cmd.OutOrStdout()
	if err := c.Save(dir); err != nil {
		return err
	}
	for _, p := range c.Validate() {
		fmt.Fprintln(w, p)
	}
	fmt.Fprintln(w, "Written. Run pw config apply to make the running town match.")
	return nil
}

func newAddRunner() *cobra.Command {
	var r town.Runner
	cmd := &cobra.Command{
		Use: "add-runner <name> --where docker|local|remote --serves q1,q2 [--count n]", Short: "Add a runner to town.yaml",
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			dir, c, err := loadTown()
			if err != nil {
				return err
			}
			r.Name = args[0]
			n, err := c.AddRunner(r)
			if err != nil {
				return err
			}
			return saveAndReport(cmd, dir, n)
		},
	}
	cmd.Flags().StringVar(&r.Where, "where", "docker", "docker, local, or remote (another machine; then pw config runner-token)")
	cmd.Flags().StringSliceVar(&r.Serves, "serves", []string{"agents"}, "queues: agents, agents:<class> (docker), watches (local, docker), calls (local, remote)")
	cmd.Flags().IntVar(&r.Count, "count", 1, "instances (1 for local and remote)")
	return cmd
}

// newRunnerToken is pw config runner-token: a registration token for a runner on another machine
// (docs/design/rings.md), shown once.
func newRunnerToken() *cobra.Command {
	return &cobra.Command{
		Use: "runner-token <name>", Short: "Issue a registration token for a runner of town.yaml: shown once, single use, for one hour",
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			var inv client.Invite
			if err := do(cmd, http.MethodPost, "/v1/runners/"+args[0]+"/invite", nil, &inv); err != nil {
				return err
			}
			c, _ := coreClient()
			fmt.Fprintf(cmd.OutOrStdout(), "On the runner's machine, in an empty folder, before %s:\n  pw runner join --url <the town's https URL> --token %s\n"+
				"(the core here is %s: another machine reaches it only through your reverse proxy or tunnel; INSTALL.md)\n",
				inv.Until.Local().Format("15:04"), inv.Token, c.URL)
			return nil
		},
	}
}

// newRevokeRunner is pw config revoke-runner: a runner's credential stops working now and the calls
// it had claimed are lost.
func newRevokeRunner() *cobra.Command {
	return &cobra.Command{
		Use: "revoke-runner <name>", Short: "Revoke a runner's credential: it gets nothing more, and the calls it had claimed are lost",
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			return post(cmd, "/v1/runners/"+args[0]+"/revoke", nil, "revoked runner "+args[0]+"; pw config runner-token "+args[0]+" admits it again")
		},
	}
}
