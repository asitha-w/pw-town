package plan

import (
	"encoding/json"
	"fmt"
	"slices"

	"gopkg.in/yaml.v3"

	"github.com/asitha-w/pw-town/internal/town"
)

// AgentRef is a step's `agent:`: the name of a profile in town.yaml `agents`, or an inline block
// whose fields override `agents.worker`.
type AgentRef struct {
	Name   string
	Inline *Inline
}

// Inline is the part of a profile a plan may set for one step. Nothing in it gives the town more reach: the
// step's connections are its `uses`, checked against the town's runners.
type Inline struct {
	Model    string  `yaml:"model,omitempty" json:"model,omitempty"`
	MaxTurns int     `yaml:"max_turns,omitempty" json:"max_turns,omitempty"`
	MaxUSD   float64 `yaml:"max_usd,omitempty" json:"max_usd,omitempty"`
}

// notStepProfiles are built-in profiles that are not field work: the Mayor's turns are made by
// the workflow.
var notStepProfiles = []string{"mayor"}

func (a *AgentRef) UnmarshalYAML(n *yaml.Node) error {
	if n.Kind == yaml.ScalarNode {
		return n.Decode(&a.Name)
	}
	var in Inline
	dec := *n
	if err := decodeStrict(&dec, &in); err != nil {
		return err
	}
	a.Inline = &in
	return nil
}

// decodeStrict refuses unknown keys in an inline block, as town.yaml does.
func decodeStrict(n *yaml.Node, v *Inline) error {
	known := map[string]bool{"model": true, "max_turns": true, "max_usd": true, "output": true}
	for i := 0; i+1 < len(n.Content); i += 2 {
		if k := n.Content[i].Value; !known[k] {
			return fmt.Errorf("line %d: agent: unknown field %q (model, max_turns, max_usd, output)", n.Content[i].Line, k)
		}
	}
	return n.Decode(v)
}

func (a AgentRef) MarshalYAML() (any, error) {
	if a.Inline != nil {
		return a.Inline, nil
	}
	return a.Name, nil
}

func (a *AgentRef) UnmarshalJSON(b []byte) error {
	if len(b) > 0 && b[0] == '"' {
		return json.Unmarshal(b, &a.Name)
	}
	a.Inline = &Inline{}
	return json.Unmarshal(b, a.Inline)
}

func (a AgentRef) MarshalJSON() ([]byte, error) {
	if a.Inline != nil {
		return json.Marshal(a.Inline)
	}
	return json.Marshal(a.Name)
}

func (a *AgentRef) check(cfg *town.Config) []string {
	if a.Inline != nil {
		in := a.Inline
		var errs []string
		if in.MaxTurns < 0 || in.MaxUSD < 0 {
			errs = append(errs, "agent: max_turns and max_usd cannot be negative")
		}
		// A plan cannot raise spend past the town's per-run limit.
		if in.MaxUSD > cfg.Limits.RunUSD {
			errs = append(errs, fmt.Sprintf("agent: max_usd %.2f is over limits.run_usd %.2f", in.MaxUSD, cfg.Limits.RunUSD))
		}
		return errs
	}
	if slices.Contains(notStepProfiles, a.Name) {
		return []string{fmt.Sprintf("agent %q is not a profile for plan steps", a.Name)}
	}
	if _, ok := cfg.Agents[a.Name]; !ok && a.Name != "worker" {
		return []string{fmt.Sprintf("no agent profile %q in town.yaml", a.Name)}
	}
	return nil
}

// Settings is the step's agent profile with every field resolved: a named profile with the
// town's defaults, or agents.worker with the inline fields over it.
func (s Step) Settings(cfg *town.Config) town.Agent {
	if s.Agent == nil {
		return cfg.AgentSettings("worker")
	}
	if s.Agent.Inline == nil {
		return cfg.AgentSettings(s.Agent.Name)
	}
	a, in := cfg.AgentSettings("worker"), s.Agent.Inline
	if in.Model != "" {
		a.Model = in.Model
	}
	if in.MaxTurns > 0 {
		a.MaxTurns = in.MaxTurns
	}
	if in.MaxUSD > 0 {
		a.MaxUSD = in.MaxUSD
	}
	return a
}
