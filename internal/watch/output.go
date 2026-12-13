package watch

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"slices"

	"github.com/asitha-w/pw-town/internal/api/client"
	"github.com/asitha-w/pw-town/internal/runes"
)

// Finding is one line of a watch's stdout.
// Hash is what tells a finding's details apart from one run to the next: a hash of its summary,
// state and details as the watch printed them. A settled finding stays settled while it holds.
func (f Finding) Hash() string {
	sum := sha256.Sum256([]byte(f.Summary + "\x00" + f.State + "\x00" + string(f.Details)))
	return hex.EncodeToString(sum[:8])
}

type Finding struct {
	Key     string          `json:"key"`
	Summary string          `json:"summary"`
	Details json.RawMessage `json:"details,omitempty"`
	Nodes   []string        `json:"nodes,omitempty"` // replaces the header's nodes for this finding
	// State is where the thing found stands now ("needs-work", "waiting", "mergeable"). When it
	// changes between runs the watch's responder runs again, up to the header's passes.
	State string `json:"state,omitempty"`
	// Respond false: this state needs no worker (it waits, or it is done).
	Respond *bool `json:"respond,omitempty"`
	// Notify is told to the overseer, once per state, as an inbox row of kind Action ("approval",
	// "merge" or "direction"): "PR 12 is mergeable: <url>" with "merge". A notify without an action
	// asks nothing: it stays on the Work and opens no row.
	Notify string `json:"notify,omitempty"`
	Action string `json:"action,omitempty"`
}

// Findings reads a run's output: one JSON object per line, or nothing. A line that is not such an
// object, output over the cap or a non-zero exit fails the run, and a failed run changes no Work.
func (s Spec) Findings(stdout []byte, exit int) ([]Finding, error) {
	if err := s.checkRun(stdout, exit); err != nil {
		return nil, err
	}
	var out []Finding
	for i, l := range bytes.Split(stdout, []byte("\n")) {
		if len(bytes.TrimSpace(l)) == 0 {
			continue
		}
		var f Finding
		if err := strict(l, &f); err != nil {
			return nil, fmt.Errorf("line %d is not a finding: %v", i+1, err)
		}
		if f.Key == "" || f.Summary == "" {
			return nil, fmt.Errorf("line %d: a finding needs key and summary", i+1)
		}
		if f.Action != "" && (f.Notify == "" || !slices.Contains([]string{"approval", "merge", "direction"}, f.Action)) {
			return nil, fmt.Errorf("line %d: action is approval, merge or direction, and goes with notify", i+1)
		}
		if len(f.Details) > 0 && f.Details[0] != '{' {
			return nil, fmt.Errorf("line %d: details must be an object", i+1)
		}
		for _, n := range f.Nodes {
			if !NodeRe.MatchString(n) {
				return nil, fmt.Errorf("line %d: %q is not a node id", i+1, n)
			}
		}
		if f.Nodes == nil {
			f.Nodes = s.Nodes
		}
		if len(f.Key) > 200 {
			return nil, errors.New("a key is at most 200 characters")
		}
		f.Summary = runes.Cut(f.Summary, 300, "")
		out = append(out, f)
	}
	return out, nil
}

// KnowLines reads the output of a watch with output: knowledge under the same
// rules as Findings: one object per line, node and type required, unknown keys refused.
func (s Spec) KnowLines(stdout []byte, exit int) ([]client.KnowLine, error) {
	if err := s.checkRun(stdout, exit); err != nil {
		return nil, err
	}
	var out []client.KnowLine
	for i, l := range bytes.Split(stdout, []byte("\n")) {
		var k client.KnowLine
		if len(bytes.TrimSpace(l)) == 0 {
			continue
		} else if err := strict(l, &k); err != nil {
			return nil, fmt.Errorf("line %d is not a knowledge line: %v", i+1, err)
		} else if !NodeRe.MatchString(k.Node) || k.Type == "" {
			return nil, fmt.Errorf("line %d: a knowledge line needs node (<type>/<slug>) and type", i+1)
		}
		out = append(out, k)
	}
	return out, nil
}

// checkRun fails a run that exited non-zero or printed more than max_output.
func (s Spec) checkRun(stdout []byte, exit int) error {
	if exit != 0 {
		return fmt.Errorf("the script exited %d", exit)
	}
	if len(stdout) > s.MaxOutput {
		return fmt.Errorf("output is %d bytes, over max_output %d", len(stdout), s.MaxOutput)
	}
	return nil
}

// strict decodes one JSON line, refusing unknown keys.
func strict(line []byte, v any) error {
	dec := json.NewDecoder(bytes.NewReader(line))
	dec.DisallowUnknownFields()
	return dec.Decode(v)
}
