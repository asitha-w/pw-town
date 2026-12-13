// Package watch is the town's watches: a small script with a
// header saying what it is, how often it runs and what to do with what it finds. No model runs
// inside a watch: each line it prints is one thing wrong right now, keyed, and tokens are spent
// only when a finding's Work runs agents.
package watch

import (
	"errors"
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// Guards no header can lift: a watch must not hammer what it watches nor flood the town.
const (
	MinEvery       = time.Minute
	MaxEvery       = 24 * time.Hour
	MaxTimeout     = 5 * time.Minute
	DefaultTimeout = 30 * time.Second
	MaxScriptSize  = 64 << 10
	DefaultOutput  = 64 << 10
	MaxOutputCap   = 1 << 20
	MaxFindings    = 50 // more in one run is a flood: one Work for the run
	MaxRespond     = 500
)

var (
	nameRe  = regexp.MustCompile(`^[a-z][a-z0-9-]{0,39}$`)
	NodeRe  = regexp.MustCompile(`^[a-z][a-z0-9-]*/[a-z0-9][a-z0-9-]*$`) // knowledge.nodes.id
	identRe = regexp.MustCompile(`^[a-z][a-z0-9-]{0,39}$`)
)

// Spec is a parsed watch: its header with defaults applied, the interpreter and the script.
type Spec struct {
	Name        string        `json:"name"`
	Every       time.Duration `json:"every"`
	Timeout     time.Duration `json:"timeout"`
	Output      string        `json:"output"` // works | knowledge
	MaxOutput   int           `json:"max_output"`
	Nodes       []string      `json:"nodes,omitempty"`
	Respond     string        `json:"respond,omitempty"`
	Role        string        `json:"role,omitempty"`        // the town's role the responder works as
	Passes      int           `json:"passes,omitempty"`      // how often the responder may run on one finding as its state changes; 0 is once
	Connections []string      `json:"connections,omitempty"` // empty: every connection of the town
	Citizen     bool          `json:"citizen,omitempty"`     // its findings' Works run as citizens (docs/design/citizens.md)
	Lang        string        `json:"lang"`                  // python3 | sh
	Script      string        `json:"-"`
}

// ValidName says whether n may name a watch.
func ValidName(n string) bool { return nameRe.MatchString(n) }

// Parse reads a watch script and checks its header against the guards. Every problem is named.
func Parse(script string) (*Spec, error) {
	if len(script) > MaxScriptSize {
		return nil, fmt.Errorf("the script is %d bytes; a watch is at most %d", len(script), MaxScriptSize)
	}
	lines := strings.Split(script, "\n")
	s := &Spec{Script: script, Timeout: DefaultTimeout, Output: "works", MaxOutput: DefaultOutput}
	switch first := strings.TrimSpace(lines[0]); {
	case first == "#!/usr/bin/env python3" || first == "#!/usr/bin/python3":
		s.Lang = "python3"
	case first == "#!/bin/sh" || first == "#!/usr/bin/env sh":
		s.Lang = "sh"
	default:
		return nil, errors.New("the first line must be #!/usr/bin/env python3 or #!/bin/sh")
	}
	var errs []string
	bad := func(f string, a ...any) { errs = append(errs, fmt.Sprintf(f, a...)) }
	seen := map[string]bool{}
	for _, l := range lines[1:] {
		l = strings.TrimRight(l, "\r")
		if !strings.HasPrefix(l, "# ") || !strings.Contains(l, ":") {
			break // the header ends at the first line that is not '# key: value'
		}
		k, v, _ := strings.Cut(strings.TrimPrefix(l, "# "), ":")
		k, v = strings.TrimSpace(k), strings.TrimSpace(v)
		if i := strings.Index(v, "  #"); i >= 0 && !strings.HasPrefix(v, `"`) {
			v = strings.TrimSpace(v[:i]) // a trailing comment
		}
		if seen[k] {
			bad("%s: given twice", k)
		}
		seen[k] = true
		switch k {
		case "pw-watch":
			s.Name = v
		case "every":
			s.Every, _ = time.ParseDuration(v)
			if s.Every == 0 {
				bad("every: a duration like 1m, 5m or 1h")
			}
		case "timeout":
			s.Timeout, _ = time.ParseDuration(v)
		case "output":
			s.Output = v
		case "max_output":
			n, err := size(v)
			if err != nil {
				bad("max_output: a size like 64kb")
			}
			s.MaxOutput = n
		case "nodes":
			s.Nodes = list(v)
		case "connections":
			s.Connections = list(v)
		case "role":
			s.Role = v
		case "passes":
			if s.Passes, _ = strconv.Atoi(v); s.Passes < 1 || s.Passes > 10 {
				bad("passes: 1 to 10")
			}
		case "citizen":
			if s.Citizen = v == "yes"; v != "yes" && v != "no" {
				bad("citizen: yes or no")
			}
		case "respond":
			if uq, err := strconv.Unquote(v); err == nil {
				v = uq
			}
			s.Respond = v
		default:
			bad("%s: not a header key (pw-watch, every, timeout, output, max_output, nodes, respond, role, passes, connections, citizen)", k)
		}
	}
	if !ValidName(s.Name) {
		bad("pw-watch: a name of lowercase letters, digits and dashes, at most 40")
	}
	if s.Every != 0 && (s.Every < MinEvery || s.Every > MaxEvery) {
		bad("every: between %s and %s, so a watch cannot hammer what it watches", MinEvery, MaxEvery)
	}
	if !seen["every"] {
		bad("every: required")
	}
	if s.Timeout <= 0 || s.Timeout > MaxTimeout {
		bad("timeout: a duration up to %s", MaxTimeout)
	} else if s.Every > 0 && s.Timeout >= s.Every {
		bad("timeout: shorter than every")
	}
	if s.Output != "works" && s.Output != "knowledge" {
		bad("output: works or knowledge")
	}
	if s.MaxOutput <= 0 || s.MaxOutput > MaxOutputCap {
		bad("max_output: at most 1mb")
	}
	for _, n := range s.Nodes {
		if !NodeRe.MatchString(n) {
			bad("nodes: %q is not a node id (<type>/<slug>)", n)
		}
	}
	for _, n := range s.Connections {
		if !identRe.MatchString(n) {
			bad("connections: %q is not a connection name", n)
		}
	}
	if len(s.Respond) > MaxRespond {
		bad("respond: at most %d characters", MaxRespond)
	}
	if len(errs) > 0 {
		return nil, errors.New("watch refused: " + strings.Join(errs, "; "))
	}
	return s, nil
}

func list(v string) []string {
	var out []string
	for _, x := range strings.Split(v, ",") {
		if x = strings.TrimSpace(x); x != "" {
			out = append(out, x)
		}
	}
	return out
}

func size(v string) (int, error) {
	v = strings.ToLower(strings.TrimSpace(v))
	mult := 1
	for suf, m := range map[string]int{"kb": 1 << 10, "mb": 1 << 20, "b": 1} {
		if strings.HasSuffix(v, suf) && (suf != "b" || !strings.HasSuffix(v, "kb") && !strings.HasSuffix(v, "mb")) {
			v, mult = strings.TrimSuffix(v, suf), m
			break
		}
	}
	n, err := strconv.Atoi(strings.TrimSpace(v))
	return n * mult, err
}

// CallsPerHour is how often it runs, for the overseer to see the load before approving.
func (s Spec) CallsPerHour() float64 { return float64(time.Hour) / float64(s.Every) }
