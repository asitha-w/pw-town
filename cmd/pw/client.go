package main

import (
	"fmt"
	"net/http"
	"os"
	"strings"

	"github.com/spf13/cobra"

	"github.com/asitha-w/pw-town/internal/api/client"
	"github.com/asitha-w/pw-town/internal/town"
)

// cl is the client of this pw run; main prints the messages it collected after the command.
var cl *client.Client

// coreClient is the client every command that talks to the core uses: PW_TOKEN and PW_CORE_URL
// (a worker, a watch script, the Doctor), else the session's token from the town folder.
func coreClient() (*client.Client, error) {
	if cl != nil {
		return cl, nil
	}
	if os.Getenv("PW_TOKEN") == "" {
		if dir, err := town.Find("."); err == nil {
			cfg, err1 := town.Load(dir)
			tok, err2 := town.ReadSecret(dir, town.TokenFile("session"))
			if err1 == nil && err2 == nil {
				cl = client.New(envOr("PW_CORE_URL", fmt.Sprintf("http://127.0.0.1:%d", cfg.Ports.Core)), tok)
				return cl, nil
			}
		}
	}
	c, err := client.FromEnv()
	if err != nil {
		return nil, err
	}
	cl = c
	return cl, nil
}

// do sends one request to the core with this run's client. A refusal keeps its status, so a 403
// ends pw with exit 4 (exitCode).
func do(cmd *cobra.Command, method, path string, in, out any) error {
	c, err := coreClient()
	if err != nil {
		return err
	}
	_, err = c.Do(cmd.Context(), method, path, in, out)
	return err
}

// post is do with POST, then prints ok.
func post(cmd *cobra.Command, path string, in any, ok string) error {
	if err := do(cmd, http.MethodPost, path, in, nil); err != nil {
		return err
	}
	fmt.Fprintln(cmd.OutOrStdout(), ok)
	return nil
}

// pageLink is the link to the town's page, with the key that lets the browser read it, made from
// the session token; with no token in the town folder, the bare address.
func pageLink(base string) string {
	base = strings.TrimSuffix(base, "/") + "/"
	if dir, err := town.Find("."); err == nil {
		if tok, err := town.ReadSecret(dir, town.TokenFile("session")); err == nil && tok != "" {
			return base + "?key=" + town.PageKey(town.HashToken(tok))
		}
	}
	return base
}
