package plan

// A step's result (one finding with evidence that cites this step's commands or knowledge nodes)
// and the Mayor's turns.

import (
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"time"

	"github.com/asitha-w/pw-town/internal/town"
)

// Result is what a worker submits with `pw result`. A step that opened a pull request names it,
// and a step that changed something may name the read that proves it worked: the Work follows
// both with code after its answer (docs/design/following-through.md).
type Result struct {
	Finding     string       `json:"finding"`
	Evidence    []Evidence   `json:"evidence"`
	Confidence  float64      `json:"confidence"`
	PullRequest *PullRequest `json:"pull_request,omitempty"`
	Verify      *Verify      `json:"verify,omitempty"`
}

// PullRequest is a pull request a step opened: its repository (owner/name) and number, and what
// to do once it merges (the playbook's next step), if anything.
type PullRequest struct {
	Repo       string `json:"repo"`
	Number     int    `json:"number"`
	AfterMerge string `json:"after_merge,omitempty"`
}

// URL is the pull request's address, as gh pr create prints it.
func (p PullRequest) URL() string {
	return fmt.Sprintf("https://github.com/%s/pull/%d", p.Repo, p.Number)
}

// Verify is a read that proves a change worked: a command through one of the step's connections
// (the tool first) whose output contains Shows.
type Verify struct {
	Connection string   `json:"connection"`
	Command    []string `json:"command"`
	Shows      string   `json:"shows"`
}

var repoRe = regexp.MustCompile(`^[A-Za-z0-9._-]+/[A-Za-z0-9._-]+$`)

// Evidence cites one tool call of this step or one knowledge node.
type Evidence struct {
	Call string `json:"call,omitempty"`
	Node string `json:"node,omitempty"`
	Note string `json:"note"`
}

// Cited says which citations exist: the step's tool call ids, and a lookup for node ids (nil
// accepts any node id).
type Cited struct {
	Calls map[string]bool
	Node  func(id string) bool
}

const (
	maxFinding  = 2000
	maxEvidence = 10
	maxNote     = 500
)

// CheckResult decodes and checks a worker's result. Its errors are what the worker is told.
func CheckResult(raw []byte, c Cited) (*Result, error) {
	var r Result
	if err := strictJSON(raw, &r); err != nil {
		return nil, fmt.Errorf(`a result is {"finding", "evidence": [{"call" or "node", "note"}], "confidence"}: %w`, err)
	}
	if n := len(strings.TrimSpace(r.Finding)); n == 0 || len(r.Finding) > maxFinding {
		return nil, fmt.Errorf("finding must be 1 to %d characters", maxFinding)
	}
	if r.Confidence < 0 || r.Confidence > 1 {
		return nil, errors.New("confidence must be a number from 0 to 1")
	}
	if err := c.check(r.Evidence); err != nil {
		return nil, err
	}
	if p := r.PullRequest; p != nil && (!repoRe.MatchString(p.Repo) || p.Number < 1 || len(p.AfterMerge) > maxFinding) {
		return nil, errors.New(`pull_request is {"repo": "owner/name", "number": 12, "after_merge": "what to do once it merges, or empty"}`)
	}
	if v := r.Verify; v != nil && (v.Connection == "" || len(v.Command) < 2 || strings.TrimSpace(v.Shows) == "" || len(v.Shows) > maxNote) {
		return nil, errors.New(`verify is {"connection": "<one your step holds>", "command": ["<tool>", "<args>"...], "shows": "<text its output contains when the change worked>"}: a read`)
	}
	return &r, nil
}

func (c Cited) check(ev []Evidence) error {
	if len(ev) == 0 {
		return errors.New("no evidence: cite a call of this step (its id from pw x) or a node")
	}
	if len(ev) > maxEvidence {
		return fmt.Errorf("at most %d evidence items", maxEvidence)
	}
	for i, e := range ev {
		switch {
		case (e.Call == "") == (e.Node == ""):
			return fmt.Errorf("evidence %d: give exactly one of call or node", i+1)
		case e.Call != "" && !c.Calls[e.Call]:
			return fmt.Errorf("evidence %d: %s is not a call of this step", i+1, e.Call)
		case e.Node != "" && c.Node != nil && !c.Node(e.Node):
			return fmt.Errorf("evidence %d: no node %s", i+1, e.Node)
		case strings.TrimSpace(e.Note) == "" || len(e.Note) > maxNote:
			return fmt.Errorf("evidence %d: note must be 1 to %d characters", i+1, maxNote)
		}
	}
	return nil
}

// Turn is what a Mayor turn returns: a plan, or a verdict on a round.
type Turn struct {
	Plan    *Doc   `json:"plan,omitempty"`
	Verdict string `json:"verdict,omitempty"` // answer | more | ask | later
	Answer  string `json:"answer,omitempty"`
	// Action is what an answer asks of the overseer: none, or the inbox kind it opens (approval,
	// merge, direction). The answer's first line then opens with the word: Approve, Merge, Decide.
	Action   string     `json:"action,omitempty"`
	Evidence []Evidence `json:"evidence,omitempty"`
	Steps    []Step     `json:"steps,omitempty"`
	Question string     `json:"question,omitempty"`
	Why      string     `json:"why,omitempty"`
	// Replies answer parked workers (more): step id → the reply its continuation carries.
	Replies map[string]string `json:"replies,omitempty"`
	// For is the parked step an ask is on behalf of: its question goes to the overseer.
	For string `json:"for,omitempty"`
	// After is how long a later verdict waits before the Work judges again (a Go duration).
	After string `json:"after,omitempty"`
	// Learn is what an answer says about a playbook: the one used and whether it held, or one the
	// Mayor writes or changes from what the Work found.
	Learn *Learn `json:"playbook,omitempty"`
}

// Learn is a Mayor's report on one playbook. Fields are the playbook's own (when, goal, steps,
// limits, cause, aliases), checked by Town knowledge against the playbook type.
type Learn struct {
	// None is why the Work taught nothing reusable; then nothing else is set.
	None    string         `json:"none,omitempty"`
	ID      string         `json:"id,omitempty"` // playbook/<slug>
	Worked  *bool          `json:"worked,omitempty"`
	Fit     *bool          `json:"fit,omitempty"` // false: it was not this Work's job; the Work counts neither way for it
	Note    string         `json:"note,omitempty"`
	Title   string         `json:"title,omitempty"`
	Summary string         `json:"summary,omitempty"`
	Fields  map[string]any `json:"fields,omitempty"`
}

// CheckTurn decodes and checks a Mayor turn. A plan is validated whole; a verdict's new steps are
// validated against the plan so far (Doc.Add does that when they are applied, so here only the
// shape is checked). The answer's evidence cites calls of the Work.
func CheckTurn(raw []byte, cfg *town.Config, c Cited) (*Turn, error) {
	var t Turn
	if err := strictJSON(raw, &t); err != nil {
		return nil, fmt.Errorf("a turn is {\"plan\": ...} or {\"verdict\": \"answer\"|\"more\"|\"ask\"|\"later\", ...}: %w", err)
	}
	if t.Plan != nil {
		if t.Verdict != "" {
			return nil, errors.New("give a plan or a verdict, not both")
		}
		return &t, t.Plan.Validate(cfg)
	}
	if t.Learn != nil && t.Verdict != "answer" {
		return nil, errors.New("a playbook report goes with an answer verdict")
	}
	switch t.Verdict {
	case "answer":
		if strings.TrimSpace(t.Answer) == "" || len(t.Answer) > maxFinding {
			return nil, fmt.Errorf("an answer must be 1 to %d characters", maxFinding)
		}
		if err := c.check(t.Evidence); err != nil {
			return nil, err
		}
		switch l := t.Learn; {
		case l == nil:
			return nil, errors.New("say what the town learned: --playbook with the playbook you used (id, worked, note) or one you write for this job (id, title, goal, steps); or --playbook 'none: <why this job will not come again>'")
		case l.None != "" && (l.ID != "" || len(l.Fields) > 0):
			return nil, errors.New("playbook: give none with its reason, or a playbook, not both")
		case l.None == "" && l.ID == "":
			return nil, errors.New("playbook: give its id (playbook/<slug>), or none with the reason")
		}
		return &t, checkAction(t.Action, t.Answer)
	case "more":
		if len(t.Steps)+len(t.Replies) == 0 || strings.TrimSpace(t.Why) == "" {
			return nil, errors.New("more needs why, and steps or replies to parked workers")
		}
		for id, r := range t.Replies {
			if strings.TrimSpace(r) == "" || len(r) > maxFinding {
				return nil, fmt.Errorf("the reply to %s must be 1 to %d characters", id, maxFinding)
			}
		}
	case "ask":
		if (strings.TrimSpace(t.Question) == "" && t.For == "") || strings.TrimSpace(t.Why) == "" {
			return nil, errors.New("ask needs why, and a question or for: the parked step whose question goes to the overseer")
		}
	case "later":
		if _, err := LaterAfter(t.After); err != nil || strings.TrimSpace(t.Why) == "" {
			return nil, fmt.Errorf("later needs why, and after: how long to wait, %s to %s (like 30m or 6h)", LaterMin, LaterMax)
		}
	default:
		return nil, fmt.Errorf("verdict must be answer, more, ask or later, not %q", t.Verdict)
	}
	return &t, nil
}

// actionWords: the word an answer's first line opens with, for each action.
var actionWords = map[string]string{"approval": "Approve", "merge": "Merge", "direction": "Decide"}

// checkAction checks an answer's action: none, or a kind the overseer acts on, said in the first line.
func checkAction(action, answer string) error {
	if action == "none" {
		return nil
	}
	w, ok := actionWords[action]
	if !ok {
		return errors.New("action: none when the answer asks nothing of the overseer; approval, merge or direction when it does")
	}
	if first, _, _ := strings.Cut(strings.TrimSpace(answer), "\n"); !strings.HasPrefix(first, w+" ") {
		return fmt.Errorf("an answer with action %s says it in its first line: %q, then what and why", action, w+" ...")
	}
	return nil
}

// The wait a later verdict may ask for.
var (
	LaterMin = time.Minute
	LaterMax = 7 * 24 * time.Hour
)

// LaterAfter is a later verdict's wait, refused outside LaterMin to LaterMax.
func LaterAfter(after string) (time.Duration, error) {
	d, err := town.ParseDuration(after)
	if err == nil && (d < LaterMin || d > LaterMax) {
		err = fmt.Errorf("after %s is not between %s and %s", d, LaterMin, LaterMax)
	}
	return d, err
}

func strictJSON(raw []byte, v any) error {
	dec := json.NewDecoder(strings.NewReader(string(raw)))
	dec.DisallowUnknownFields()
	return dec.Decode(v)
}
