package runner

// A remote runner: a folder on any machine with the town's URL, the runner's credential and the
// logins of the connections it holds. It reaches the core over its API only, over https (or on
// this machine), and has no database address, password or DBOS (docs/design/rings.md).

import (
	"context"
	"encoding/json"
	"log/slog"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/asitha-w/pw-town/internal/api/client"
	"github.com/asitha-w/pw-town/internal/town"
)

// Folder is a remote runner's runner.json: the town it carries calls for and its name there.
type Folder struct {
	URL    string `json:"url"`
	Runner string `json:"runner"`
}

// LoadFolder reads a remote runner's folder and its credential.
func LoadFolder(dir string) (Folder, string, error) {
	var f Folder
	b, err := os.ReadFile(filepath.Join(dir, town.RunnerFile))
	if err != nil || json.Unmarshal(b, &f) != nil || f.Runner == "" {
		return f, "", refuse("%s is not a runner's folder (pw runner join): %v", dir, err)
	}
	cred, err := town.ReadSecret(dir, town.CredentialFile(f.Runner))
	if err != nil || cred == "" {
		return f, "", refuse("runner %s has no credential in %s: pw runner join again", f.Runner, dir)
	}
	return f, cred, client.Reachable(f.URL)
}

// Join exchanges a registration token for the runner's credential and makes dir its folder.
func Join(ctx context.Context, dir, url, token string) (Folder, error) {
	url = strings.TrimRight(url, "/")
	if err := client.Reachable(url); err != nil {
		return Folder{}, refuse("%v", err)
	}
	var j client.Joined
	if _, err := client.New(url, "").Do(ctx, "POST", "/v1/runners/join", map[string]string{"token": token}, &j); err != nil {
		return Folder{}, err
	}
	f := Folder{URL: url, Runner: j.Runner}
	b, _ := json.MarshalIndent(f, "", "  ")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return f, err
	}
	if err := town.WriteSecret(dir, town.CredentialFile(j.Runner), j.Credential); err != nil {
		return f, err
	}
	return f, os.WriteFile(filepath.Join(dir, town.RunnerFile), append(b, '\n'), 0o600)
}

// Holding asks the core what the runner of a folder holds, as town.yaml connections.
func Holding(ctx context.Context, core *client.Client) (client.Holding, map[string]town.Connection, error) {
	var h client.Holding
	if _, err := core.Do(ctx, "GET", "/v1/runners/self", nil, &h); err != nil {
		return h, nil, err
	}
	held := map[string]town.Connection{}
	for n, cn := range h.Connections {
		held[n] = town.Connection{Tool: cn.Tool, Context: cn.Context, Check: cn.Check}
	}
	return h, held, nil
}

// RunRemote is a remote runner: it checks the logins of the connections it holds, then carries
// their calls and heartbeats until ctx ends.
func RunRemote(ctx context.Context, dir, version string, log *slog.Logger) error {
	f, cred, err := LoadFolder(dir)
	if err != nil {
		return err
	}
	core := client.New(f.URL, cred)
	h, held, err := Holding(ctx, core)
	if err != nil {
		return refuse("runner %s at %s: %v", f.Runner, f.URL, err)
	}
	if err := town.ConnectionsReady(dir, held); err != nil {
		return refuse("%v (in %s: pw connection add or pw connection login)", err, dir)
	}
	log.Info("runner up", "name", h.Runner, "where", "remote", "town", f.URL, "holds", strings.Join(slices.Sorted(maps.Keys(held)), ","))
	go (&Carrier{Dir: dir, Remote: true, Held: held, Core: core, Log: log}).Carry(ctx)
	beat(ctx, core, client.Heartbeat{ID: h.Runner, Name: h.Runner, Where: "remote", Serves: h.Serves, Version: version, StartedAt: time.Now().UTC()}, log)
	return nil
}
