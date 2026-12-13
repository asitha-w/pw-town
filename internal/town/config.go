package town

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"gopkg.in/yaml.v3"
)

// File is the town's desired state, relative to the town folder.
const File = "town.yaml"

// Config is town.yaml. An unknown key is refused.
type Config struct {
	Version     int                   `yaml:"version"`
	ID          string                `yaml:"id"`
	Name        string                `yaml:"name"`
	Ports       Ports                 `yaml:"ports"`
	Runners     []Runner              `yaml:"runners"`
	Connections map[string]Connection `yaml:"connections"`
	Agents      map[string]Agent      `yaml:"agents"`
	Limits      Limits                `yaml:"limits"`
	HITL        HITL                  `yaml:"hitl"`
	// Levels: a playbook reaches finish after FinishAfter Works on its version ended well since its
	// last miss (docs/design/levels.md)
	Levels struct {
		FinishAfter int `yaml:"finish_after"`
	} `yaml:"levels"`
	// Follow: how a Work follows its change after its answer (docs/design/following-through.md):
	// a pull request or a verify read is read every Every; an open pull request, or a landed change
	// with no proof, is told to the overseer once after TellAfter; a finding back within CameBack of
	// a verified end is a miss
	Follow struct {
		Every     Duration `yaml:"every"`
		TellAfter Duration `yaml:"tell_after"`
		CameBack  Duration `yaml:"came_back"`
	} `yaml:"follow"`
	// Findings: a watch run printing more new findings than Flood starts one flood Work for them all
	Findings struct {
		Flood int `yaml:"flood"`
	} `yaml:"findings"`
	// Environment is the overseer's words about where the town works, given to the Mayor and to
	// every worker: where the repositories are checked out, what to read first, what "dev" means,
	// how they like work done.
	Environment string `yaml:"environment,omitempty"`
	// Watermark is the one line the town's workers end everything with that they write where
	// others read it (a pull request, an issue, a comment), followed by the Work's id. Parts are
	// separated by colons, the overseer's own first: "me:Platform Watch". Empty: no line.
	Watermark string `yaml:"watermark,omitempty"`
	// Roles are the live roles, by name: read from the database by the core, never from the file.
	Roles     map[string]Role     `yaml:"-"`
	Playbooks map[string]Playbook `yaml:"-"` // the playbook nodes of Town knowledge, by id

	doc *yaml.Node // the file as read, so Save keeps its comments
}

type Ports struct {
	Core     int `yaml:"core"`
	Postgres int `yaml:"postgres"`
}

type Runner struct {
	Name        string   `yaml:"name"`
	Where       string   `yaml:"where"`
	Count       int      `yaml:"count,omitempty"`
	Serves      []string `yaml:"serves"`
	Autostart   *bool    `yaml:"autostart,omitempty"`
	ExecutorIDs []string `yaml:"executor_ids,omitempty"`
}

// Instances is count with its default.
func (r Runner) Instances() int { return max(r.Count, 1) }

// AutoStart is autostart with its default: on for where: local.
func (r Runner) AutoStart() bool {
	if r.Autostart != nil {
		return *r.Autostart
	}
	return r.Where == "local"
}

// Connection is how the town reaches one system: a tool, the town's own login for it and, for
// kubectl and gcx, the context it targets.
type Connection struct {
	Tool    string `yaml:"tool"`
	Context string `yaml:"context,omitempty"`
	Label   string `yaml:"label,omitempty"` // your words for what it reaches: "Production cluster"
	// Agreement is what a worker using this connection is told it may and may not do; Never is
	// the commands the broker refuses whatever the worker thinks (word sequences: "gh pr merge").
	// Empty: the tool's defaults (Terms).
	Agreement string   `yaml:"agreement,omitempty"`
	Never     []string `yaml:"never,omitempty"`
	// Changes is what a change made through it counts as: none (read only: every change is
	// refused), propose (a person reviews it before it takes effect) or finish (it takes effect
	// directly). A Work's playbook must have earned that level, or the operator give leave. Reads
	// are commands the operator says only read, by their first words ("kubectl exec -n db pg-0 --
	// psql -c"), beside the tool's own (guard.Read).
	Changes string   `yaml:"changes,omitempty"`
	Reads   []string `yaml:"reads,omitempty"`
	// Namespaces holds a kubectl connection to these namespaces (guard.Namespaces); empty: any.
	Namespaces []string `yaml:"namespaces,omitempty"`
	// Check is the read-only command (the tool first) the Doctor runs to see that the connection
	// logs in and reaches its system; empty: the tool's own. Repair is a shell command the Doctor
	// runs once when the check fails, such as the script that starts a port-forward.
	Check  string `yaml:"check,omitempty"`
	Repair string `yaml:"repair,omitempty"`
	// Runner is the runner that holds its login and carries its calls (docs/design/rings.md);
	// empty: the town's local runner.
	Runner string `yaml:"runner,omitempty"`
}

// Holder is the runner that holds connection name's login: its runner:, else the first local
// runner; "" when the town has neither.
func (c *Config) Holder(name string) string {
	if r := c.Connections[name].Runner; r != "" {
		return r
	}
	for _, r := range c.Runners {
		if r.Where == "local" {
			return r.Name
		}
	}
	return ""
}

// Held is the connections runner holds, by name.
func (c *Config) Held(runner string) map[string]Connection {
	out := map[string]Connection{}
	for n, cn := range c.Connections {
		if c.Holder(n) == runner {
			out[n] = cn
		}
	}
	return out
}

// terms are each tool's default agreement and never list.
var terms = map[string]struct {
	text  string
	never []string
}{
	"kubectl": {"Read only: get, describe, logs, top, events. Change nothing in the cluster.",
		[]string{"kubectl delete", "kubectl apply", "kubectl edit", "kubectl patch", "kubectl replace", "kubectl create", "kubectl scale",
			"kubectl drain", "kubectl cordon", "kubectl rollout restart", "kubectl rollout undo", "kubectl exec", "kubectl cp"}},
	"az": {"Read only: show, list and graph queries. Change nothing in Azure, read no secret.",
		[]string{"az delete", "az create", "az update", "az set", "az start", "az stop", "az restart", "az keyvault secret"}},
	"gh": {"Read issues, pull requests and runs. When the brief asks for a change, clone the repository, work on a new branch and open a " +
		"pull request, in the repository's own style for branches, commits and titles; its body says it was opened by the town's agent. " +
		"Then stop: never merge, never push to the default branch, never force-push, never close or delete what others made.",
		[]string{"gh pr merge", "gh pr close", "gh repo delete", "gh secret", "gh variable", "gh auth token", "gh release create",
			"gh workflow run", "git push --force", "git push -f", "git push origin main", "git push origin master"}},
	"gcx": {"Read metrics, logs, alerts and dashboards. Change nothing in Grafana.",
		[]string{"gcx api", "gcx login", "gcx config", "gcx resources push", "gcx resources delete"}},
}

// The levels, lowest first (docs/design/levels.md), and Changes's value for a read-only
// connection.
var (
	Levels      = []string{"look", "propose", "finish"}
	ChangesNone = "none"
)

// Terms is the connection's agreement and never list, with the tool's defaults. A read-only
// connection's default agreement says so, whatever the tool's would allow.
func (cn Connection) Terms() (string, []string) {
	t := terms[cn.Tool]
	if len(cn.Never) > 0 {
		t.never = cn.Never
	}
	if cn.Agreement == "" && cn.Count() == ChangesNone {
		t.text = cmp(readOnly[cn.Tool], t.text)
	}
	return cmp(cn.Agreement, t.text), t.never
}

// readOnly is a tool's default agreement on a connection whose changes are none, where the
// tool's own allows changes.
var readOnly = map[string]string{"gh": "Read only: issues, pull requests, runs and code. Change nothing: no branch, no pull request, no comment."}

// Count is what a change through the connection counts as: changes, none when unset.
func (cn Connection) Count() string { return cmp(cn.Changes, ChangesNone) }

// Agent is an agent profile: the model one kind of agent runs on and what one run may spend.
type Agent struct {
	Model    string  `yaml:"model,omitempty"`
	MaxTurns int     `yaml:"max_turns,omitempty"`
	MaxUSD   float64 `yaml:"max_usd,omitempty"`
}

type Limits struct {
	RunUSD      float64 `yaml:"run_usd"`
	WatchDayUSD float64 `yaml:"watch_day_usd"`
	MaxRounds   int     `yaml:"max_rounds"`
	WorkUSD     float64 `yaml:"work_usd"`
	TownDayUSD  float64 `yaml:"town_day_usd"`
	HistoryDays int     `yaml:"history_days,omitempty"` // DBOS's record of finished work is kept this long
	RecordDays  int     `yaml:"record_days,omitempty"`  // town.record keeps each record this long, then its day's totals
}

// RecordKeep is how many days town.record keeps each record before upkeep leaves only its
// day's totals: limits.record_days, 90 by default.
func (l Limits) RecordKeep() int {
	if l.RecordDays <= 0 {
		return 90
	}
	return l.RecordDays
}

// History is how long DBOS keeps the record of finished work: limits.history_days, 14 by default.
func (l Limits) History() time.Duration {
	days := l.HistoryDays
	if days <= 0 {
		days = 14
	}
	return time.Duration(days) * 24 * time.Hour
}

type HITL struct {
	QuestionTimeout     Duration `yaml:"question_timeout"`
	OnQuestionTimeout   string   `yaml:"on_question_timeout"`
	MaxQuestionsPerStep int      `yaml:"max_questions_per_step"`
}

// Duration is a Go duration that also takes days ("7d").
type Duration time.Duration

// Every is a duration as a person writes it: 6h, 1h30m, 90s, never 6h0m0s.
func Every(d time.Duration) string {
	s := d.String()
	if strings.HasSuffix(s, "m0s") {
		s = s[:len(s)-2]
	}
	if strings.HasSuffix(s, "h0m") {
		s = s[:len(s)-2]
	}
	return s
}

func ParseDuration(s string) (time.Duration, error) {
	if d, ok := strings.CutSuffix(s, "d"); ok {
		n, err := strconv.Atoi(d)
		if err != nil || n < 0 {
			return 0, fmt.Errorf("bad duration %q", s)
		}
		return time.Duration(n) * 24 * time.Hour, nil
	}
	return time.ParseDuration(s)
}

func (d *Duration) UnmarshalYAML(n *yaml.Node) error {
	v, err := ParseDuration(n.Value)
	*d = Duration(v)
	return err
}

func (d Duration) MarshalYAML() (any, error) {
	v := time.Duration(d)
	for _, u := range []struct {
		d time.Duration
		s string
	}{{24 * time.Hour, "d"}, {time.Hour, "h"}, {time.Minute, "m"}, {time.Second, "s"}} {
		if v != 0 && v%u.d == 0 {
			return fmt.Sprintf("%d%s", v/u.d, u.s), nil
		}
	}
	return v.String(), nil
}

func (d Duration) D() time.Duration { return time.Duration(d) }

// BuiltinAgents are the agent profiles every town has; others may be added.
var BuiltinAgents = []string{"mayor", "worker"}

// Defaults is the config of a new town before init sets id and name.
func Defaults() Config {
	c := Config{
		Version:     1,
		Ports:       Ports{Core: 7480, Postgres: 7432},
		Connections: map[string]Connection{},
		Agents: map[string]Agent{
			"mayor":  {Model: "opus"}, // few turns, and a wrong plan costs several worker runs
			"worker": {Model: "sonnet"},
		},
		Limits: Limits{RunUSD: 1, WatchDayUSD: 2, MaxRounds: 3, WorkUSD: 3, TownDayUSD: 20},
		HITL: HITL{QuestionTimeout: Duration(4 * time.Hour), OnQuestionTimeout: "assume",
			MaxQuestionsPerStep: 2},
	}
	c.Findings.Flood = 10
	c.Levels.FinishAfter = 3
	c.Follow.Every, c.Follow.TellAfter, c.Follow.CameBack = Duration(10*time.Minute), Duration(24*time.Hour), Duration(7*24*time.Hour)
	return c
}

// AgentSettings is a profile with every unset field taken from the defaults.
func (c *Config) AgentSettings(name string) Agent {
	a, d := c.Agents[name], Defaults().Agents[name]
	if a.Model == "" {
		a.Model = cmp(d.Model, "sonnet")
	}
	if a.MaxTurns == 0 {
		a.MaxTurns = cmpInt(d.MaxTurns, 30)
	}
	if a.MaxUSD == 0 {
		a.MaxUSD = d.MaxUSD
		if a.MaxUSD == 0 {
			a.MaxUSD = c.Limits.RunUSD
		}
	}
	return a
}

func cmp(a, b string) string {
	if a != "" {
		return a
	}
	return b
}

func cmpInt(a, b int) int {
	if a != 0 {
		return a
	}
	return b
}

// Load reads dir/town.yaml over the defaults. It refuses unknown keys; it does not validate.
func Load(dir string) (*Config, error) {
	b, err := os.ReadFile(filepath.Join(dir, File))
	if err != nil {
		return nil, err
	}
	return Parse(b)
}

// Parse is Load for bytes.
func Parse(b []byte) (*Config, error) {
	c := Defaults()
	dec := yaml.NewDecoder(bytes.NewReader(b))
	dec.KnownFields(true)
	if err := dec.Decode(&c); err != nil {
		return nil, fmt.Errorf("%s: %w", File, err)
	}
	for _, name := range BuiltinAgents { // a profile named in the file replaces the default whole
		if _, ok := c.Agents[name]; !ok {
			c.Agents[name] = Defaults().Agents[name]
		}
	}
	var doc yaml.Node
	if err := yaml.Unmarshal(b, &doc); err == nil && len(doc.Content) > 0 {
		c.doc = &doc
	}
	return &c, nil
}

// Marshal writes the file: the document as read with the changed values (comments kept), or the
// struct for a new town.
func (c *Config) Marshal() ([]byte, error) {
	var fresh yaml.Node
	if err := fresh.Encode(c); err != nil {
		return nil, err
	}
	doc := &yaml.Node{Kind: yaml.DocumentNode, Content: []*yaml.Node{&fresh}}
	if c.doc != nil {
		merge(c.doc.Content[0], &fresh)
		doc = c.doc
	}
	var buf bytes.Buffer
	enc := yaml.NewEncoder(&buf)
	enc.SetIndent(2)
	if err := enc.Encode(doc); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

// merge makes old carry new's values, keeping old's comments and key order; keys only in new are
// appended, keys gone from new are removed.
func merge(old, new *yaml.Node) {
	if old.Kind == yaml.SequenceNode && new.Kind == yaml.SequenceNode {
		for i := range new.Content {
			if i < len(old.Content) {
				merge(old.Content[i], new.Content[i])
			} else {
				old.Content = append(old.Content, new.Content[i])
			}
		}
		old.Content = old.Content[:len(new.Content)]
		return
	}
	if old.Kind != yaml.MappingNode || new.Kind != yaml.MappingNode {
		*old = *keepComments(old, new)
		return
	}
	for i := 0; i < len(old.Content); {
		k := old.Content[i]
		if !slices.ContainsFunc(new.Content, func(n *yaml.Node) bool { return n.Value == k.Value }) {
			old.Content = slices.Delete(old.Content, i, i+2)
			continue
		}
		i += 2
	}
	for i := 0; i < len(new.Content); i += 2 {
		k, v := new.Content[i], new.Content[i+1]
		if j := slices.IndexFunc(old.Content, func(n *yaml.Node) bool { return n.Value == k.Value }); j >= 0 && j%2 == 0 {
			merge(old.Content[j+1], v)
		} else {
			old.Content = append(old.Content, k, v)
		}
	}
}

func keepComments(old, new *yaml.Node) *yaml.Node {
	n := *new
	n.HeadComment, n.LineComment, n.FootComment = old.HeadComment, old.LineComment, old.FootComment
	if old.Kind == new.Kind && old.Style != 0 {
		n.Style = old.Style
	}
	return &n
}

// Save writes dir/town.yaml.
func (c *Config) Save(dir string) error {
	b, err := c.Marshal()
	if err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(dir, File), b, 0o644)
}

// ConfigError is one thing wrong with a config: the key's path and what is wrong. A Warning does not
// make the config invalid.
type ConfigError struct {
	Path, Message string
	Warning       bool
}

func (p ConfigError) String() string {
	if p.Warning {
		return "warning: " + p.Path + ": " + p.Message
	}
	return p.Path + ": " + p.Message
}

var (
	reName   = regexp.MustCompile(`^[a-z0-9-]{1,32}$`)
	reClass  = regexp.MustCompile(`^[a-z][a-z0-9-]*$`)
	reHHMM   = regexp.MustCompile(`^([01][0-9]|2[0-3]):[0-5][0-9]$`)
	dnsLabel = regexp.MustCompile(`^[a-z0-9]([-a-z0-9]{0,61}[a-z0-9])?$`) // a namespace name
	tools    = []string{"kubectl", "az", "gh", "gcx"}
)

// Errors is Validate without the warnings.
func (c *Config) Errors() []ConfigError {
	var out []ConfigError
	for _, p := range c.Validate() {
		if !p.Warning {
			out = append(out, p)
		}
	}
	return out
}

// Validate checks every rule a town.yaml must keep.
func (c *Config) Validate() []ConfigError {
	var ps []ConfigError
	bad := func(path, f string, a ...any) {
		ps = append(ps, ConfigError{Path: path, Message: fmt.Sprintf(f, a...)})
	}
	warn := func(path, f string, a ...any) {
		ps = append(ps, ConfigError{Path: path, Message: fmt.Sprintf(f, a...), Warning: true})
	}
	if c.Version != 1 {
		bad("version", "must be 1")
	}
	if !reName.MatchString(c.Name) {
		bad("name", "%q must match [a-z0-9-]{1,32}", c.Name)
	}
	if !strings.HasPrefix(c.ID, "twn-") {
		bad("id", "%q must start with twn- (set by pw init)", c.ID)
	}
	if c.Ports.Core <= 0 || c.Ports.Postgres <= 0 || c.Ports.Core == c.Ports.Postgres {
		bad("ports", "core and postgres must be two different positive ports")
	}
	if len(c.Watermark) > 80 || strings.ContainsAny(c.Watermark, "\n`") {
		bad("watermark", "is one line of at most 80 characters, without backticks")
	}
	names, execs := map[string]bool{}, map[string]bool{}
	for i, r := range c.Runners {
		p := fmt.Sprintf("runners[%d]", i)
		if !reName.MatchString(r.Name) {
			bad(p+".name", "%q must match [a-z0-9-]{1,32}", r.Name)
		}
		if names[r.Name] {
			bad(p+".name", "runner %q is defined twice", r.Name)
		}
		names[r.Name] = true
		if r.Where != "local" && r.Where != "docker" && r.Where != "remote" {
			bad(p+".where", "%q must be local, docker or remote", r.Where)
		}
		if r.Count < 0 || (r.Where != "docker" && r.Count > 1) {
			bad(p+".count", "must be 1 for where: local or remote, at least 1 otherwise")
		}
		if len(r.Serves) == 0 && r.Where != "local" { // the local runner serves nothing until it holds a login
			bad(p+".serves", "runner %q serves nothing", r.Name)
		}
		for _, q := range r.Serves {
			agents := q == "agents" || strings.HasPrefix(q, "agents:") && reClass.MatchString(q[len("agents:"):])
			switch {
			case agents && r.Where != "docker":
				bad(p+".serves", "%q: agents think in a container, with no login; serve it from a docker runner", q)
			case q == "calls" && r.Where == "docker":
				bad(p+".serves", "calls run with the connections' logins, which never enter a container: a local or remote runner serves calls")
			case q != "calls" && r.Where == "remote":
				bad(p+".serves", "%q: a remote runner serves calls only (docs/design/rings.md)", q)
			case agents || q == "watches" || q == "calls":
			default:
				bad(p+".serves", "%q is not agents, agents:<class>, watches or calls", q)
			}
		}
		if len(r.ExecutorIDs) > 0 && len(r.ExecutorIDs) != r.Instances() {
			warn(p+".executor_ids", "has %d ids for count %d; pw config apply fixes it", len(r.ExecutorIDs), r.Instances())
		}
		for _, e := range r.ExecutorIDs {
			if execs[e] {
				bad(p+".executor_ids", "%q is used twice in the town", e)
			}
			execs[e] = true
		}
	}
	for name, cn := range c.Connections {
		p := "connections." + name
		if !reClass.MatchString(name) {
			bad(p, "the name must match [a-z][a-z0-9-]*")
		}
		if !slices.Contains(tools, cn.Tool) {
			bad(p+".tool", "%q must be kubectl, az, gh or gcx", cn.Tool)
		}
		if h := c.Holder(name); !slices.ContainsFunc(c.Runners, func(r Runner) bool { return r.Name == h && r.Where != "docker" && slices.Contains(r.Serves, "calls") }) {
			bad(p+".runner", "%q must name a local or remote runner that serves calls", h)
		}
		if cn.Check != "" && strings.Fields(cn.Check)[0] != cn.Tool {
			bad(p+".check", "must be a %s command", cn.Tool)
		}
		if cn.Context != "" && cn.Tool != "kubectl" && cn.Tool != "gcx" {
			bad(p+".context", "only kubectl and gcx connections have a context")
		}
		if cn.Count() != ChangesNone && !slices.Contains(Levels[1:], cn.Count()) {
			bad(p+".changes", "%q must be none, propose or finish", cn.Changes)
		}
		if len(cn.Namespaces) > 0 && (cn.Tool != "kubectl" || slices.ContainsFunc(cn.Namespaces, func(n string) bool { return !dnsLabel.MatchString(n) })) {
			bad(p+".namespaces", "only a kubectl connection is held to namespaces, each a namespace name")
		}
		for _, r := range cn.Reads {
			if w := strings.Fields(r); len(w) < 2 || w[0] != cn.Tool && !(cn.Tool == "gh" && w[0] == "git") {
				bad(p+".reads", "%q must be a %s command: the tool and at least its verb", r, cn.Tool)
			}
		}
	}
	for _, name := range BuiltinAgents {
		if _, ok := c.Agents[name]; !ok {
			bad("agents."+name, "the built-in profile is missing")
		}
	}
	for name, a := range c.Agents {
		if a.MaxTurns < 0 || a.MaxUSD < 0 {
			bad("agents."+name, "numbers must not be negative")
		}
	}
	l := c.Limits
	if l.RunUSD <= 0 || l.WatchDayUSD <= 0 || l.WorkUSD <= 0 || l.TownDayUSD <= 0 ||
		l.MaxRounds <= 0 {
		bad("limits", "every limit must be positive")
	}
	h := c.HITL
	if h.OnQuestionTimeout != "assume" && h.OnQuestionTimeout != "fail" {
		bad("hitl.on_question_timeout", "%q must be assume or fail", h.OnQuestionTimeout)
	}
	if h.QuestionTimeout <= 0 || h.MaxQuestionsPerStep < 0 {
		bad("hitl", "timeouts must be positive")
	}
	if c.Findings.Flood < 1 {
		bad("findings.flood", "must be at least 1")
	}
	if c.Levels.FinishAfter < 1 {
		bad("levels.finish_after", "must be at least 1")
	}
	if f := c.Follow; f.Every < Duration(time.Minute) || f.TellAfter <= f.Every || f.CameBack <= 0 {
		bad("follow", "every must be at least 1m, tell_after longer than every, came_back positive")
	}
	return ps
}

// Queues is every queue some runner serves.
func (c *Config) Queues() []string {
	var qs []string
	for _, r := range c.Runners {
		qs = append(qs, r.Serves...)
	}
	slices.Sort(qs)
	return slices.Compact(qs)
}
