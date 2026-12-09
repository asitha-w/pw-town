package town

import (
	"fmt"
	"strings"
	"time"
)

// The kinds of town.defs: what a definition is. Each is the word of its ids (watch-3, role-2, job-1).
const (
	WatchKind = "watch"
	RoleKind  = "role"
	JobKind   = "job"
)

// A job is standing work with no script: a goal for a worker of one role, on a schedule. It is new
// reach, so the overseer approves it as a watch is approved; each run goes through intake onto
// the job's Thread, where the worker's result goes to a Mayor turn.
type Job struct {
	Name  string        `json:"name"`
	Every time.Duration `json:"every"`
	Role  string        `json:"role"`
	Goal  string        `json:"-"`
}

// The schedule a job may keep: it pays for an agent each time.
const (
	JobMinEvery = time.Hour
	JobMaxEvery = 24 * time.Hour
)

// ParseJob reads a job file: header lines `# pw-job: <name>`, `# every: <duration>` and
// `# role: <role>`, then the goal. With c nil the role is not checked: a stored job's was, when
// it was proposed.
func ParseJob(text string, c *Config) (Job, error) {
	var j Job
	lines := strings.Split(strings.ReplaceAll(text, "\r\n", "\n"), "\n")
	i := 0
	for ; i < len(lines); i++ {
		k, v, ok := strings.Cut(strings.TrimPrefix(lines[i], "# "), ":")
		if !strings.HasPrefix(lines[i], "# ") || !ok {
			break
		}
		switch v = strings.TrimSpace(v); k {
		case "pw-job":
			j.Name = v
		case "role":
			j.Role = v
		case "every":
			d, err := ParseDuration(v)
			if err != nil {
				return j, fmt.Errorf("line %d: every: %v", i+1, err)
			}
			j.Every = d
		default:
			return j, fmt.Errorf("line %d: unknown header %q (pw-job, every, role)", i+1, k)
		}
	}
	j.Goal = strings.TrimSpace(strings.Join(lines[i:], "\n"))
	role := c == nil
	if c != nil {
		_, role = c.Roles[j.Role]
	}
	switch {
	case !ValidJobName(j.Name):
		return j, fmt.Errorf("the first line is `# pw-job: <name>`, a name of lower-case letters, digits and dashes")
	case j.Every < JobMinEvery || j.Every > JobMaxEvery:
		return j, fmt.Errorf("`# every:` is %s to %s", JobMinEvery, JobMaxEvery)
	case !role:
		return j, fmt.Errorf("`# role:` names one of the town's roles (pw role list), not %q", j.Role)
	case j.Goal == "" || len(j.Goal) > 4000:
		return j, fmt.Errorf("the goal after the header is 1 to 4000 characters")
	}
	return j, nil
}
