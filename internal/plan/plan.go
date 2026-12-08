package plan

// The plan language: a goal and its steps, validated against the town before anything runs.

import (
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"

	"gopkg.in/yaml.v3"

	"github.com/asitha-w/pw-town/internal/town"
)

// Doc is a plan: data run by the one investigation workflow.
type Doc struct {
	Goal  string   `yaml:"goal" json:"goal"`
	Nodes []string `yaml:"nodes,omitempty" json:"nodes,omitempty"`
	Steps []Step   `yaml:"steps" json:"steps"`
	Done  string   `yaml:"done,omitempty" json:"done,omitempty"`
}

// Step is one piece of work: an agent (a worker on a runner) or an ask (the Thread waits on you).
type Step struct {
	ID       string    `yaml:"id" json:"id"`
	Name     string    `yaml:"name,omitempty" json:"name,omitempty"` // <domain>-<goal>, how people read an agent step
	Do       string    `yaml:"do" json:"do"`
	After    []string  `yaml:"after,omitempty" json:"after,omitempty"`
	Skip     string    `yaml:"skip,omitempty" json:"skip,omitempty"`
	Role     string    `yaml:"role,omitempty" json:"role,omitempty"`         // a role of the town: what kind of worker this step's agent is
	Playbook string    `yaml:"playbook,omitempty" json:"playbook,omitempty"` // the playbook this step is part of
	Agent    *AgentRef `yaml:"agent,omitempty" json:"agent,omitempty"`
	Queue    string    `yaml:"queue,omitempty" json:"queue,omitempty"`
	Uses     []string  `yaml:"uses,omitempty" json:"uses,omitempty"`
	Prompt   string    `yaml:"prompt,omitempty" json:"prompt,omitempty"`
	Question string    `yaml:"question,omitempty" json:"question,omitempty"`
}

// Step kinds.
const (
	DoAgent = "agent"
	DoAsk   = "ask"
)

// Step states, as `status` in skip and done rules.
const (
	Finished = "done"
	Failed   = "failed"
	Skipped  = "skipped"
	Parked   = "parked"
)

// Hard limits that no plan can raise.
const (
	MaxStepsPerRound = 8
	MaxSteps         = 16
	maxPrompt        = 4000
)

var (
	idRe    = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9-]{0,31}$`)
	notName = regexp.MustCompile(`[^a-z0-9]+`)
)

// AgentName is an agent run's name as people read it: <domain>-<goal> in lower case, words joined
// by dashes, at most 48 characters. The domain is the system or area, the goal a few words.
func AgentName(domain, goal string) string {
	s := strings.Trim(notName.ReplaceAllString(strings.ToLower(domain+"-"+goal), "-"), "-")
	if len(s) > 48 {
		s = strings.Trim(s[:48], "-")
	}
	return s
}

// Parse decodes a plan (YAML or JSON) and validates it against the town.
func Parse(raw []byte, cfg *town.Config) (*Doc, error) {
	var d Doc
	dec := yaml.NewDecoder(strings.NewReader(string(raw)))
	dec.KnownFields(true)
	if err := dec.Decode(&d); err != nil {
		return nil, fmt.Errorf("plan is not valid: %w", err)
	}
	if err := d.Validate(cfg); err != nil {
		return nil, err
	}
	return &d, nil
}

// Validate checks a whole plan before it runs.
func (d *Doc) Validate(cfg *town.Config) error {
	var errs []string
	if strings.TrimSpace(d.Goal) == "" {
		errs = append(errs, "goal is empty")
	}
	errs = append(errs, checkSteps(nil, d.Steps, cfg)...)
	if d.Done != "" {
		if _, err := PlanRule(d.Done); err != nil {
			errs = append(errs, "done: "+err.Error())
		}
	}
	return rejected(errs)
}

// Add appends the steps a judge turn asked for, validated against the steps already in the plan.
func (d *Doc) Add(steps []Step, cfg *town.Config) error {
	if err := rejected(checkSteps(d.Steps, steps, cfg)); err != nil {
		return err
	}
	d.Steps = append(d.Steps, steps...)
	return nil
}

func rejected(errs []string) error {
	if len(errs) == 0 {
		return nil
	}
	return errors.New("plan rejected: " + strings.Join(errs, "; "))
}

// checkSteps validates the new steps of one round; old are the steps already in the plan.
func checkSteps(old, steps []Step, cfg *town.Config) []string {
	var errs []string
	if len(steps) == 0 || len(steps) > MaxStepsPerRound {
		errs = append(errs, fmt.Sprintf("a round needs 1 to %d steps, this one has %d", MaxStepsPerRound, len(steps)))
	}
	if n := len(old) + len(steps); n > MaxSteps {
		errs = append(errs, fmt.Sprintf("an investigation has at most %d steps, this would make %d", MaxSteps, n))
	}
	seen := map[string]bool{}
	for _, s := range old {
		seen[s.ID] = true
	}
	for i := range steps {
		s := &steps[i]
		if !idRe.MatchString(s.ID) {
			errs = append(errs, fmt.Sprintf("step id %q: use a short id like A or check-config", s.ID))
		}
		if seen[s.ID] {
			errs = append(errs, fmt.Sprintf("step id %q used twice", s.ID))
		}
		if s.Name != "" && s.Name != AgentName(s.Name, "") {
			errs = append(errs, fmt.Sprintf("step %s name %q: use <domain>-<goal> in lower case with dashes, at most 48 characters", s.ID, s.Name))
		}
		// After must point at earlier steps, which also rules out cycles.
		for _, dep := range s.After {
			if !seen[dep] {
				errs = append(errs, fmt.Sprintf("step %s: after %q, which is not an earlier step", s.ID, dep))
			}
		}
		if s.Skip != "" {
			if _, err := PlanRule(s.Skip); err != nil {
				errs = append(errs, fmt.Sprintf("step %s skip: %v", s.ID, err))
			}
		}
		for _, e := range checkKind(s, cfg) {
			errs = append(errs, fmt.Sprintf("step %s: %s", s.ID, e))
		}
		seen[s.ID] = true
	}
	return errs
}

// checkKind checks the fields of one step's kind, and fills defaults.
func checkKind(s *Step, cfg *town.Config) []string {
	var errs []string
	has := func(cond bool, field string) {
		if cond {
			errs = append(errs, fmt.Sprintf("a %s step takes no %s", s.Do, field))
		}
	}
	switch s.Do {
	case DoAgent:
		if strings.TrimSpace(s.Prompt) == "" || len(s.Prompt) > maxPrompt {
			errs = append(errs, fmt.Sprintf("prompt must be 1 to %d characters", maxPrompt))
		}
		if s.Agent == nil {
			s.Agent = &AgentRef{Name: "worker"}
		}
		errs = append(errs, s.Agent.check(cfg)...)
		if s.Queue == "" {
			s.Queue = "agents"
		}
		if s.Queue != "agents" && (!strings.HasPrefix(s.Queue, "agents:") || s.Queue == "agents:staff") {
			errs = append(errs, fmt.Sprintf("queue %q: use agents or agents:<class>", s.Queue))
		} else if !slices.Contains(cfg.Queues(), s.Queue) {
			errs = append(errs, fmt.Sprintf("no runner serves queue %q", s.Queue))
		}
		if s.Role == MayorRole {
			errs = append(errs, "role mayor is the overseer's instructions for you, not a worker's role")
		} else if role, ok := cfg.Roles[s.Role]; s.Role != "" && !ok {
			errs = append(errs, fmt.Sprintf("role %q: the town has no such role", s.Role))
		} else if len(s.Uses) == 0 {
			s.Uses = role.Connections
		}
		if _, ok := cfg.Playbooks[s.Playbook]; s.Playbook != "" && !ok {
			errs = append(errs, fmt.Sprintf("playbook %q: Town knowledge has no such playbook", s.Playbook))
		}
		for _, id := range s.Uses {
			errs = append(errs, checkConnection(id, cfg)...)
		}
		has(s.Question != "", "question")
	case DoAsk:
		if strings.TrimSpace(s.Question) == "" || len(s.Question) > maxPrompt {
			errs = append(errs, fmt.Sprintf("question must be 1 to %d characters", maxPrompt))
		}
		has(s.Agent != nil || s.Queue != "" || s.Prompt != "" || len(s.Uses) > 0, "agent, queue, prompt or uses")
	default:
		errs = append(errs, fmt.Sprintf("do must be agent or ask, not %q", s.Do))
	}
	return errs
}

func checkConnection(id string, cfg *town.Config) []string {
	if _, ok := cfg.Connections[id]; !ok {
		return []string{fmt.Sprintf("no connection %q", id)}
	}
	return nil
}

// Ready is the steps that have not started (no status) and whose after are all done or skipped.
func (d *Doc) Ready(status map[string]string) []Step {
	var out []Step
	for _, s := range d.Steps {
		if status[s.ID] != "" {
			continue
		}
		if !slices.ContainsFunc(s.After, func(dep string) bool { return status[dep] != Finished && status[dep] != Skipped }) {
			out = append(out, s)
		}
	}
	return out
}

// Skips reports whether a step's skip rule holds at start time. A rule that errors does not skip.
func (s Step) Skips(results map[string]any, status map[string]string) bool {
	return holds(PlanRule, s.Skip, vars(results, status))
}

// Finished reports whether the plan's done rule holds, so the investigation answers without a
// judge turn. An empty rule never holds: the judge decides.
func (d *Doc) Finished(results map[string]any, status map[string]string) bool {
	return holds(PlanRule, d.Done, vars(results, status))
}

func vars(results map[string]any, status map[string]string) map[string]any {
	if results == nil {
		results = map[string]any{}
	}
	if status == nil {
		status = map[string]string{}
	}
	return map[string]any{"results": results, "status": status}
}
