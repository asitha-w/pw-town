package main

import (
	"fmt"
	"os"
	"os/exec"

	"github.com/spf13/cobra"

	"github.com/asitha-w/pw-town/internal/runner"
	"github.com/asitha-w/pw-town/internal/town"
)

func newConnection() *cobra.Command {
	conn := &cobra.Command{Use: "connection", Short: "The town's connections: a tool, the town's own login for it, and the agreement on its use"}
	var name string
	add := &cobra.Command{
		Use:   "add kube|gcx --context <ctx> [--name <name>]",
		Short: "Add a connection: the town's own kubeconfig or gcx (Grafana CLI) config for one context",
		Long: "Copy one context of your kubeconfig (minified and flattened) or of your gcx config into the town's\n" +
			"secrets and add the connection to town.yaml with the tool's read-only agreement. Its login is what the\n" +
			"town's broker can reach: give the town a context that can only do what you would let it. Then: pw config apply.",
		Args: cobra.ExactArgs(1),
	}
	var kctx string
	add.RunE = func(cmd *cobra.Command, args []string) error {
		if args[0] != "kube" && args[0] != "gcx" {
			return exitErr(ExitError, "pw connection add takes kube or gcx; for az and gh use pw connection login az|gh")
		}
		if kctx == "" {
			return exitErr(ExitError, "--context is required")
		}
		if name == "" {
			name = args[0] + "-" + slugify(kctx)
		}
		tool := map[string]string{"kube": "kubectl", "gcx": "gcx"}[args[0]]
		if f, ok := runnerFolder(); ok { // a remote runner's machine: the login lands here, town.yaml is the session's
			body, _, err := map[string]func(string) ([]byte, string, error){"kubectl": town.KubeconfigFor, "gcx": func(x string) ([]byte, string, error) {
				b, err := town.GcxConfigFor(x)
				return b, "", err
			}}[tool](kctx)
			if err == nil {
				err = town.WriteConnection(".", name, tool, body)
			}
			return heldHere(cmd, f, name, town.Connection{Tool: tool, Context: kctx}, err)
		}
		dir, c, err := loadTown()
		if err != nil {
			return err
		}
		if args[0] == "gcx" {
			body, err := town.GcxConfigFor(kctx)
			if err != nil {
				return err
			}
			n, err := withConnection(c, name, town.Connection{Tool: "gcx", Context: kctx})
			if err != nil {
				return err
			}
			if err := town.WriteConnection(dir, name, "gcx", body); err != nil {
				return err
			}
			return saveConnection(cmd, dir, n, name)
		}
		body, plugin, err := town.KubeconfigFor(kctx)
		if err != nil {
			return err
		}
		n, err := withConnection(c, name, town.Connection{Tool: "kubectl", Context: kctx})
		if err != nil {
			return err
		}
		if plugin != "" {
			fmt.Fprintf(cmd.OutOrStdout(), "The context logs in with %s; it must be installed where the local runner runs.\n", plugin)
		}
		if err := town.WriteConnection(dir, name, "kubectl", body); err != nil {
			return err
		}
		return saveConnection(cmd, dir, n, name)
	}
	add.Flags().StringVar(&kctx, "context", "", "the kubectl or gcx context")
	add.Flags().StringVar(&name, "name", "", "the connection's name (default kube-<context> or gcx-<context>)")

	login := &cobra.Command{
		Use:   "login az|gh [--name <name>]",
		Short: "Log the town in to az or gh with its own login (at a terminal: the tool asks you to log in)",
		Long: "Run az login or gh auth login with the town's own config folder, so the login is the town's and not\n" +
			"yours. A new connection goes into town.yaml with the tool's default agreement; one already there keeps its terms.",
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			tool := args[0]
			if tool != "az" && tool != "gh" {
				return exitErr(ExitError, "pw connection login takes az or gh")
			}
			if name == "" {
				name = tool
			}
			f, remote := runnerFolder()
			dir, c, err := ".", &town.Config{}, error(nil)
			if !remote {
				if dir, c, err = loadTown(); err != nil {
					return err
				}
			}
			n, err := withConnection(c, name, town.Connection{Tool: tool})
			if err != nil && !remote {
				return err
			}
			argv := map[string][]string{"az": {"az", "login"}, "gh": {"gh", "auth", "login", "--insecure-storage"}}[tool]
			x := exec.Command(argv[0], argv[1:]...)
			x.Env = append(os.Environ(), town.LoginEnv(dir, name, tool)...)
			x.Stdin, x.Stdout, x.Stderr = os.Stdin, os.Stdout, os.Stderr
			os.MkdirAll(dir+"/"+town.ConnectionDir(name), 0o700)
			if err := x.Run(); err != nil {
				return exitErr(ExitError, "%s login: %v", tool, err)
			}
			if err := town.LockConnection(dir, name); err != nil || remote {
				return heldHere(cmd, f, name, town.Connection{Tool: tool}, err)
			}
			return saveConnection(cmd, dir, n, name)
		},
	}
	login.Flags().StringVar(&name, "name", "", "the connection's name (default az or gh)")
	conn.AddCommand(add, login, newConnectionCheck())
	return conn
}

// withConnection is c with connection name added on its tool's default terms, or nil when name is
// in town.yaml already with that tool and context: a login writes only the login, never the terms.
func withConnection(c *town.Config, name string, cn town.Connection) (*town.Config, error) {
	if old, ok := c.Connections[name]; !ok {
		return c.WithConnection(name, cn)
	} else if old.Tool != cn.Tool || old.Context != cn.Context {
		return nil, exitErr(ExitRefused, "connection %s is in town.yaml already, as %s %s: give another --name", name, old.Tool, old.Context)
	}
	return nil, nil
}

// saveConnection writes town.yaml with the new connection (n; nil: it was there, and town.yaml
// stays as it is) and says who it logs in as.
func saveConnection(cmd *cobra.Command, dir string, n *town.Config, name string) error {
	if n == nil {
		fmt.Fprintf(cmd.OutOrStdout(), "Connection %s logged in again; its terms in town.yaml are as they were\n", name)
		return nil
	} else if err := n.Save(dir); err != nil {
		return err
	}
	who, err := town.ConnectionAccount(dir, name, n.Connections[name])
	if err != nil {
		who = "check failed: " + who
	}
	fmt.Fprintf(cmd.OutOrStdout(), "Connection %s added (%s), with the default agreement. Now: pw config apply; pw list connection then shows it by id\n", name, who)
	return nil
}

// runnerFolder is the remote runner's folder this command runs in, when it runs in one.
func runnerFolder() (runner.Folder, bool) {
	if _, err := town.Find("."); err == nil {
		return runner.Folder{}, false
	}
	f, _, err := runner.LoadFolder(".")
	return f, err == nil
}

// heldHere reports a login stored in a remote runner's folder, and what the session sets in town.yaml
// so that the connection is held by this runner (only the session changes town.yaml).
func heldHere(cmd *cobra.Command, f runner.Folder, name string, cn town.Connection, err error) error {
	if err != nil {
		return err
	}
	ctx := map[bool]string{true: ", context: " + cn.Context}[cn.Context != ""]
	fmt.Fprintf(cmd.OutOrStdout(), "The login of connection %s is in this runner's folder. In the town folder:\n  pw config set connections.%s \"{tool: %s%s, runner: %s}\"\n  pw config apply\nthen restart this runner (pw runner --dir .).\n",
		name, name, cn.Tool, ctx, f.Runner)
	return nil
}

func slugify(s string) string {
	out := []rune{}
	for _, r := range s {
		switch {
		case r >= 'a' && r <= 'z', r >= '0' && r <= '9':
			out = append(out, r)
		case r >= 'A' && r <= 'Z':
			out = append(out, r+32)
		default:
			if len(out) > 0 && out[len(out)-1] != '-' {
				out = append(out, '-')
			}
		}
	}
	return string(out)
}
