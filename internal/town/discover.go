package town

// Discovery of the logins on this machine: pw init only proposes connections.

import (
	"context"
	"fmt"
	"os/exec"
	"regexp"
	"strings"
	"time"
)

// Discovery is what pw init found on the machine.
type Discovery struct {
	Kube   []string // kubectl contexts
	Azure  []string // az subscriptions (names)
	GitHub string   // the gh login, "" when not signed in
	Tools  map[string]bool
}

func probe(timeout time.Duration, name string, args ...string) (string, bool) {
	if _, err := exec.LookPath(name); err != nil {
		return "", false
	}
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	out, err := exec.CommandContext(ctx, name, args...).Output()
	return strings.TrimSpace(string(out)), err == nil
}

// Discover probes kubectl, az and gh, each with a timeout; a missing tool is "not found".
func Discover() *Discovery {
	d := &Discovery{Tools: map[string]bool{}}
	for _, t := range tools {
		_, err := exec.LookPath(t)
		d.Tools[t] = err == nil
	}
	if out, ok := probe(5*time.Second, "kubectl", "config", "get-contexts", "-o", "name"); ok {
		d.Kube = strings.Fields(out)
	}
	if out, ok := probe(15*time.Second, "az", "account", "list", "--query", "[].name", "-o", "tsv"); ok && out != "" {
		d.Azure = strings.Split(out, "\n")
	}
	if out, ok := probe(10*time.Second, "gh", "api", "user", "--jq", ".login"); ok {
		d.GitHub = out
	}
	return d
}

var reSlug = regexp.MustCompile(`[^a-z0-9]+`)

func slug(s string) string {
	return strings.Trim(reSlug.ReplaceAllString(strings.ToLower(s), "-"), "-")
}

// Proposals are the connections discovery suggests, as name -> (connection, what it reads).
func (d *Discovery) Proposals() []struct {
	Name, What string
	ID         Connection
} {
	var out []struct {
		Name, What string
		ID         Connection
	}
	if d == nil {
		return out
	}
	add := func(name, what string, id Connection) {
		if len(name) > 30 {
			name = name[:30]
		}
		out = append(out, struct {
			Name, What string
			ID         Connection
		}{strings.Trim(name, "-"), what, id})
	}
	for _, k := range d.Kube {
		add("kube-"+slug(k), "read Kubernetes context "+k, Connection{Tool: "kubectl", Context: k})
	}
	if len(d.Azure) > 0 {
		add("az", "read Azure ("+strings.Join(d.Azure, ", ")+")", Connection{Tool: "az"})
	}
	if d.GitHub != "" {
		add("gh", "read GitHub as "+d.GitHub, Connection{Tool: "gh"})
	}
	return out
}

// annotate adds the proposals to town.yaml as commented-out connections.
func (d *Discovery) annotate(b []byte) []byte {
	ps := d.Proposals()
	if len(ps) == 0 {
		return b
	}
	var c strings.Builder
	c.WriteString("# Found by pw init. Each needs the town's own login: pw connection add <name> (in your terminal).\n")
	for _, p := range ps {
		ctx := ""
		if p.ID.Context != "" {
			ctx = ", context: " + p.ID.Context
		}
		fmt.Fprintf(&c, "#   %s: {tool: %s%s}\n", p.Name, p.ID.Tool, ctx)
	}
	return []byte(strings.Replace(string(b), "\nconnections:", "\n"+c.String()+"connections:", 1))
}
