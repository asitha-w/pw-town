package main

import (
	"bytes"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"time"

	"github.com/spf13/cobra"

	"github.com/asitha-w/pw-town/internal/town"
)

func newApply() *cobra.Command {
	return &cobra.Command{
		Use:   "apply",
		Short: "Make the running town match town.yaml: Docker services and local runners; idempotent",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			dir, c, err := loadTown()
			if err != nil {
				return err
			}
			return apply(cmd, dir, c)
		},
	}
}

// apply writes executor ids and compose.yaml, brings up the Docker services, (re)starts local
// runners whose config changed, and records the applied copy.
func apply(cmd *cobra.Command, dir string, c *town.Config) error {
	w := cmd.OutOrStdout()
	if ps := c.Errors(); len(ps) > 0 {
		return exitErr(ExitRefused, "town.yaml is not valid: %s (pw config validate)", ps[0])
	}
	if c.EnsureExecutorIDs() {
		if err := c.Save(dir); err != nil {
			return err
		}
		fmt.Fprintln(w, "wrote executor ids into town.yaml")
	}
	cur, _ := c.Marshal()
	old, _ := os.ReadFile(filepath.Join(dir, town.Applied))
	changed := !bytes.Equal(cur, old)
	compose, err := c.Compose(town.Image(version))
	if err != nil {
		return err
	}
	if err := town.EnsureMounts(dir); err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(dir, town.PrivDir, "compose.yaml"), compose, 0o600); err != nil {
		return err
	}
	args := []string{"up", "-d", "--remove-orphans"}
	if changed {
		args = append(args, "--force-recreate") // town.yaml is copied into each container at start
	}
	up := town.ComposeCmd(dir, c, args...)
	up.Stdout, up.Stderr = cmd.ErrOrStderr(), cmd.ErrOrStderr()
	if err := up.Run(); err != nil {
		return exitErr(ExitError, "docker compose: %v (is Docker running? pw doctor)", err)
	}
	pw, _ := os.Executable()
	for _, r := range c.Runners {
		if r.Where != "local" {
			continue
		}
		ran, _ := os.ReadFile(buildStamp(dir, r.Name))
		if what := startWhy(r.Name, changed, localRunning(dir, c, r), string(ran)); what != "" {
			if err := town.ConnectionsReady(dir, c.Held(r.Name)); err != nil { // the runner would refuse to start, and every brokered call would wait
				return exitErr(ExitError, "local runner %s cannot start: %v", r.Name, err)
			}
			if err := c.StartLocal(dir, pw, r); err != nil {
				return exitErr(ExitError, "local runner %s: %v", r.Name, err)
			}
			fmt.Fprintln(w, what)
		}
	}
	// the applied snapshot is what pw config diff compares against: a town running a config it
	// does not record would show a wrong diff, so a failed write is an error
	if err := os.WriteFile(filepath.Join(dir, town.Applied), cur, 0o644); err != nil {
		return exitErr(ExitError, "applied, but could not record it (pw config diff is wrong until the next apply): %v", err)
	}
	town.Register(dir, c)
	if changed {
		fmt.Fprintln(w, "applied town.yaml")
	} else {
		fmt.Fprintln(w, "nothing changed")
	}
	return nil
}

// startWhy is the line apply prints when it (re)starts local runner name, or "": town.yaml changed,
// it is not running, or it runs another build of pw (ran, written at its start), as after an upgrade.
func startWhy(name string, changed, alive bool, ran string) string {
	if changed || !alive {
		return "started local runner " + name
	}
	return map[bool]string{true: "restarted local runner " + name + ": it ran another build of pw than this one, " + build()}[ran != build()]
}

func build() string { return version + " " + commit }
func buildStamp(dir, name string) string {
	return filepath.Join(dir, town.StateDir, "runners", name+".build")
}

// localRunning says whether a local runner's service or process is alive.
func localRunning(dir string, c *town.Config, r town.Runner) bool { return c.LocalAlive(dir, r) }

func newUp() *cobra.Command {
	return &cobra.Command{
		Use:   "up",
		Short: "Start the town (pw config apply), wait until the core answers, and print the address of the town's page",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			dir, c, err := loadTown()
			if err != nil {
				return err
			}
			if err := apply(cmd, dir, c); err != nil {
				return err
			}
			url := fmt.Sprintf("http://127.0.0.1:%d", c.Ports.Core)
			for deadline := time.Now().Add(120 * time.Second); ; time.Sleep(time.Second) {
				if r, err := http.Get(url + "/health"); err == nil && r.StatusCode == 200 {
					r.Body.Close()
					break
				}
				if time.Now().After(deadline) {
					return exitErr(ExitError, "the core did not answer %s/health in 2 minutes: pw doctor", url)
				}
			}
			fmt.Fprintf(cmd.OutOrStdout(), "Town %s is up. The town's page: %s\n", c.Name, pageLink(url))
			return nil
		},
	}
}

func newDown() *cobra.Command {
	var remove bool
	cmd := &cobra.Command{
		Use:   "down",
		Short: "Stop the town: Docker services and local runners (data stays in the town folder)",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			dir, c, err := loadTown()
			if err != nil {
				return err
			}
			for _, r := range c.Runners {
				if r.Where == "local" {
					c.StopLocal(dir, r, remove)
				}
			}
			d := town.ComposeCmd(dir, c, "down")
			d.Stdout, d.Stderr = cmd.ErrOrStderr(), cmd.ErrOrStderr()
			if err := d.Run(); err != nil {
				return exitErr(ExitError, "docker compose down: %v", err)
			}
			fmt.Fprintf(cmd.OutOrStdout(), "Town %s is down.\n", c.Name)
			return nil
		},
	}
	cmd.Flags().BoolVar(&remove, "remove", false, "also remove the local runners' launchd/systemd units")
	return cmd
}
