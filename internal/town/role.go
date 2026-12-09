package town

import (
	"fmt"
	"regexp"
	"strings"
)

// Role is what kind of worker a step's agent is: instructions in the overseer's words, the connections
// it needs and, when it matters, the model. The Mayor names one per agent step (role:), a watch
// one for its responder. Roles live in town.defs (kind role); the core keeps the live ones in
// Config.Roles.
type Role struct {
	Name        string   `json:"name"`
	Version     int      `json:"version"`
	Short       string   `json:"short,omitempty"`       // its short id, P<n>
	About       string   `json:"about"`                 // one line: what the Mayor picks it by
	Connections []string `json:"connections,omitempty"` // the connections a step with this role uses when it names none
	Model       string   `json:"model,omitempty"`
	// Quiet: a watch's responder with this role puts no "has an answer" item in the inbox. Its
	// answer stays on the Thread; the watch tells the overseer when there is something for them.
	Quiet bool   `json:"quiet,omitempty"`
	Body  string `json:"body"`
}

// Playbook is a playbook node of Town knowledge: how the town does one job, written for the Mayor.
// The Mayor reads the one that matches and shapes its plan from it; a step may name the one it
// follows (playbook:). The core keeps the current ones in Config.Playbooks.
type Playbook struct {
	ID       string `json:"id"`       // playbook/<slug>
	Title    string `json:"title"`    // the job
	Summary  string `json:"summary"`  // the job in one sentence (the node's state)
	Text     string `json:"text"`     // the whole playbook as the Mayor reads it
	Reviewed bool   `json:"reviewed"` // the overseer has read this version
}

var reRole = regexp.MustCompile(`^[a-z][a-z0-9-]{0,39}$`)

// ValidJobName says whether n may name a job: as a role's name.
func ValidJobName(n string) bool { return reRole.MatchString(n) }

// ParseRole reads a role file: header lines `# pw-role: <name>`, `# about: <one line>`, and
// optionally `# connections: a, b` and `# model: opus`, then the instructions.
func ParseRole(text string, c *Config) (Role, error) {
	var r Role
	lines := strings.Split(strings.ReplaceAll(text, "\r\n", "\n"), "\n")
	i := 0
	for ; i < len(lines); i++ {
		k, v, ok := strings.Cut(strings.TrimPrefix(lines[i], "# "), ":")
		if !strings.HasPrefix(lines[i], "# ") || !ok {
			break
		}
		switch v = strings.TrimSpace(v); k {
		case "pw-role":
			r.Name = v
		case "about":
			r.About = v
		case "model":
			r.Model = v
		case "quiet":
			r.Quiet = v == "true"
		case "connections":
			for _, connection := range strings.Split(v, ",") {
				if connection = strings.TrimSpace(connection); connection != "" {
					r.Connections = append(r.Connections, connection)
				}
			}
		default:
			return r, fmt.Errorf("line %d: unknown header %q (pw-role, about, connections, model, quiet)", i+1, k)
		}
	}
	r.Body = strings.TrimSpace(strings.Join(lines[i:], "\n"))
	switch {
	case !reRole.MatchString(r.Name):
		return r, fmt.Errorf("the first line is `# pw-role: <name>`, a name of lower-case letters, digits and dashes")
	case r.About == "" || len(r.About) > 200:
		return r, fmt.Errorf("`# about:` is one line of at most 200 characters: what the Mayor picks the role by")
	case r.Body == "" || len(r.Body) > 12000:
		return r, fmt.Errorf("the instructions after the header are 1 to 12000 characters")
	}
	for _, k := range r.Connections {
		if _, ok := c.Connections[k]; !ok {
			return r, fmt.Errorf("connections: the town has no connection %q", k)
		}
	}
	return r, nil
}
