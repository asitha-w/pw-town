package doctor

import (
	"context"
	"fmt"
	"net/http"
	"os/exec"
	"slices"
	"strings"
	"time"

	"github.com/asitha-w/pw-town/internal/api/client"
	"github.com/asitha-w/pw-town/internal/town"
)

// Exec runs one command (the tool first) as a connection of the town on this machine.
type Exec func(ctx context.Context, connection string, argv []string) (stdout, stderr string, code int)

// Problems is every problem seen now: the town folder's side of the catalogue and, when the core
// answers, the core's side.
func Problems(ctx context.Context, dir string, c *town.Config, core *client.Client) []town.Problem {
	h := town.CoreHealth(c.Ports.Core, 2*time.Second)
	out := town.CheckLocal(dir, c, h)
	if !h.Up || core == nil {
		return out
	}
	var seen []town.Problem
	cctx, cancel := context.WithTimeout(ctx, 6*time.Second)
	defer cancel()
	core.Do(cctx, http.MethodGet, "/v1/problems", nil, &seen)
	for _, i := range seen {
		if !slices.ContainsFunc(out, func(o town.Problem) bool { return o.ID == i.ID && o.Subject == i.Subject }) {
			out = append(out, i) // postgres-down is seen from both sides
		}
	}
	return out
}

// townChecks are the checks of the town section after the install checks, in the order shown:
// the name people read and the catalogue ids that fail it.
var townChecks = []struct {
	name string
	ids  []string
}{
	{"core", []string{"core-down"}},
	{"database", []string{"postgres-down"}},
	{"town.yaml", []string{"config-invalid", "config-drift"}},
	{"runners", []string{"runner-missing", "local-runner-dead"}},
	{"queues", []string{"queue-unserved", "queue-backed-up"}},
	{"workflows", []string{"workflow-stuck", "work-dead", "waits-differ"}},
	{"claude answers", []string{"claude-auth", "claude-limited"}},
	{"spend", []string{"spend-near", "spend-over"}},
	{"kill switch", []string{"town-stopped"}},
	{"watches", []string{"watch-failing"}},
	{"knowledge", []string{"knowledge-invalid"}},
	{"disk", []string{"disk-low"}},
}

// Town is the town section: this machine's install checks, then one line per check of the
// catalogue, or one per problem when a check fails. Outside a town (c nil) it is the install
// checks alone.
func Town(dir string, c *town.Config, problems []town.Problem) []client.Health {
	var out []client.Health
	for _, check := range Install(dir, c) {
		if check.Name == "disk" {
			continue // disk-low covers the town folder
		}
		line := client.Health{Section: "town", Name: check.Name, OK: check.OK, Detail: check.Detail}
		if !check.OK {
			line.Severity, line.Fix = "broken", check.Fix
		}
		out = append(out, line)
	}
	if c == nil {
		return out
	}
	for _, group := range townChecks {
		failing := false
		for _, p := range problems {
			if !slices.Contains(group.ids, p.ID) {
				continue
			}
			failing = true
			name := group.name
			if _, subject, ok := strings.Cut(p.Subject, ":"); ok {
				name += ": " + subject // one line per runner, queue or watch
			}
			severity := p.Severity
			if severity == "note" {
				severity = "degraded"
			}
			out = append(out, client.Health{Section: "town", Name: name, Severity: severity,
				Detail: p.Title + ": " + p.Evidence, Fix: p.Fix})
		}
		if !failing {
			out = append(out, client.Health{Section: "town", Name: group.name, OK: true})
		}
	}
	return out
}

// reach is each tool's fixed read-only command that proves its connection logs in and reaches
// its system; a connection's check: in town.yaml replaces it.
var reach = map[string][]string{
	"kubectl": {"kubectl", "auth", "whoami"},
	"az":      {"az", "account", "show"},
	"gh":      {"gh", "auth", "status"},
	"gcx":     {"gcx", "datasources", "list"},
}

// Connections is the connection section: one line for each connection of the town, or for each
// named in only. deep also asks a kubectl login what it may change.
func Connections(ctx context.Context, dir string, c *town.Config, only []string, deep bool, run Exec) []client.Health {
	names := make([]string, 0, len(c.Connections))
	for name := range c.Connections {
		if len(only) == 0 || slices.Contains(only, name) {
			names = append(names, name)
		}
	}
	slices.Sort(names)
	out := make([]client.Health, 0, len(names))
	for _, name := range names {
		if h := c.Holder(name); slices.ContainsFunc(c.Runners, func(r town.Runner) bool { return r.Name == h && r.Where == "remote" }) {
			out = append(out, client.Health{Section: "connection", Name: name, OK: true, Detail: "held by runner " + h + " on another machine: its login is not checked here"})
			continue
		}
		out = append(out, examine(ctx, dir, name, c.Connections[name], deep, run))
	}
	return out
}

// examine checks one connection: its login files, then that it reaches its system. When it does
// not and the connection has a repair command, the repair is run once and the check again.
func examine(ctx context.Context, dir, name string, conn town.Connection, deep bool, run Exec) client.Health {
	line := client.Health{Section: "connection", Name: name}
	if err := town.ConnectionFiles(dir, name, conn); err != nil {
		line.Severity, line.Detail, line.Fix = "broken", err.Error(), "pw connection add or ! pw connection login "+name
		return line
	}
	line.Detail, line.OK = reaches(ctx, name, conn, run)
	if !line.OK && conn.Repair != "" {
		if err := repair(ctx, conn.Repair); err != nil {
			line.Repair = "failed: " + err.Error()
		} else if line.Detail, line.OK = reaches(ctx, name, conn, run); line.OK {
			line.Repair = "repaired"
		} else {
			line.Repair = "failed: the check still fails after the repair"
		}
	}
	if !line.OK {
		line.Severity, line.Fix = "broken", cmp(conn.Repair, "! pw connection login "+name)
		return line
	}
	if deep && conn.Tool == "kubectl" && conn.Check == "" {
		line.Detail += writeAccess(ctx, name, run)
	}
	line.Detail += map[bool]string{true: "; read only (changes: none)", false: "; a change through it counts as " + conn.Count()}[conn.Count() == town.ChangesNone]
	return line
}

// reaches runs the connection's check and returns what was seen in one line, and whether it passed.
func reaches(ctx context.Context, name string, conn town.Connection, run Exec) (string, bool) {
	argv := reach[conn.Tool]
	if conn.Check != "" {
		argv = strings.Fields(conn.Check)
	}
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	stdout, stderr, code := run(ctx, name, argv)
	if code != 0 {
		return firstLine(strings.TrimSpace(stderr + "\n" + stdout)), false
	}
	return summarize(conn.Tool, argv, stdout+"\n"+stderr), true
}

// writeAccess says whether a kubectl login can change anything, as words to add to its line.
func writeAccess(ctx context.Context, name string, run Exec) string {
	stdout, _, code := run(ctx, name, []string{"kubectl", "auth", "can-i", "--list"})
	if code != 0 {
		return ""
	}
	rules := CanWrite(stdout)
	if len(rules) == 0 {
		return "; its login reads only"
	}
	return fmt.Sprintf("; its login CAN WRITE (%d rules: %s): only its changes setting and the broker's word lists keep a worker from writing",
		len(rules), strings.Join(rules[:min(3, len(rules))], ", "))
}

// repair runs a connection's repair command with the overseer's shell, for at most a minute.
func repair(ctx context.Context, command string) error {
	ctx, cancel := context.WithTimeout(ctx, 60*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "sh", "-c", command)
	cmd.WaitDelay = 2 * time.Second
	if out, err := cmd.CombinedOutput(); err != nil {
		return fmt.Errorf("%v: %s", err, firstLine(strings.TrimSpace(string(out))))
	}
	return nil
}

// Report counts the lines of one run of the Doctor and names its state.
func Report(cause string, lines []client.Health) client.HealthReport {
	r := client.HealthReport{Cause: cause, State: "healthy", Checks: len(lines), Lines: lines}
	for _, line := range lines {
		switch {
		case line.Repair == "repaired":
			r.Repaired++
		case !line.OK:
			r.Failing++
			if line.Severity == "broken" {
				r.State = "broken"
			} else if r.State == "healthy" {
				r.State = "degraded"
			}
		}
	}
	return r
}

// writeVerbs are the RBAC verbs that change something.
var writeVerbs = []string{"*", "create", "update", "patch", "delete", "deletecollection", "escalate", "bind", "impersonate"}

// CanWrite reads `kubectl auth can-i --list` and returns the rules that allow a write, as
// "resource [verbs]".
func CanWrite(out string) []string {
	var w []string
	for _, line := range strings.Split(out, "\n") {
		open, end := strings.LastIndex(line, "["), strings.LastIndex(line, "]")
		fields := strings.Fields(line)
		if open < 0 || end < open || len(fields) == 0 {
			continue
		}
		if strings.HasPrefix(fields[0], "selfsubject") {
			continue // asking what you yourself may do changes nothing: every login can
		}
		verbs := strings.Fields(line[open+1 : end])
		if slices.ContainsFunc(verbs, func(v string) bool { return slices.Contains(writeVerbs, v) }) {
			w = append(w, fields[0]+" ["+strings.Join(verbs, " ")+"]")
		}
	}
	return w
}

// summarize turns a passed check's output into one line.
func summarize(tool string, argv []string, out string) string {
	switch {
	case len(argv) < 3 || !slices.Equal(argv, reach[tool]):
	case tool == "kubectl":
		for _, line := range strings.Split(out, "\n") {
			if f := strings.Fields(line); len(f) >= 2 && f[0] == "Username" {
				return "as " + f[1]
			}
		}
	case tool == "az":
		return fmt.Sprintf("%d subscriptions visible", strings.Count(out, `"subscriptionId"`))
	case tool == "gcx":
		return fmt.Sprintf("%d datasources visible", max(strings.Count(out, `"uid"`), strings.Count(out, "\n")-1))
	case tool == "gh":
		for _, line := range strings.Split(out, "\n") {
			if strings.Contains(line, "Logged in to") {
				return strings.TrimLeft(strings.TrimSpace(line), "✓ ")
			}
		}
	}
	return cmp(firstLine(strings.TrimSpace(out)), "ok")
}

func cmp(a, b string) string {
	if a != "" {
		return a
	}
	return b
}
