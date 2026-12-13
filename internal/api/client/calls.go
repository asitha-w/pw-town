package client

import (
	"time"
)

// Call is one brokered command: what pw x asks for (Connection, Tool, Argv, Reason, Folder,
// TimeoutS) and what the core answers (ID, State, Rule, ExitCode, Stdout, Stderr). State is running,
// done, refused (Rule says why) or lost (no runner finished it). The Doctor uses it for its checks.
type Call struct {
	ID         string   `json:"id,omitempty"`
	Connection string   `json:"connection,omitempty"`
	Tool       string   `json:"tool,omitempty"`
	Argv       []string `json:"argv,omitempty"`
	Reason     string   `json:"reason,omitempty"`
	Folder     string   `json:"folder,omitempty"` // a worker's folder, relative to its work folder
	TimeoutS   int      `json:"timeout_s,omitempty"`
	State      string   `json:"state,omitempty"`
	Rule       string   `json:"rule,omitempty"`
	ExitCode   *int     `json:"exit_code,omitempty"`
	Stdout     string   `json:"stdout,omitempty"`
	Stderr     string   `json:"stderr,omitempty"`
	Runner     string   `json:"runner,omitempty"` // the runner that carried it
}

// Level is the level a playbook's version has earned, and the evidence for it, as the town
// computes it from its record (docs/design/levels.md); on a call record, the level the call was
// judged at (operator for the overseer's own pw x).
type Level struct {
	Playbook   string     `json:"playbook,omitempty"`
	Title      string     `json:"title,omitempty"`
	Version    string     `json:"version,omitempty"`
	Level      string     `json:"level"` // look | propose | finish | operator
	Reviewed   bool       `json:"reviewed"`
	ReviewedAt *time.Time `json:"reviewed_at,omitempty"` // when the overseer marked this version reviewed
	Good       int        `json:"good"`                  // Works on the version that ended well since the last miss
	Need       int        `json:"need"`                  // levels.finish_after
	Misses     int        `json:"misses"`
	LastMiss   *time.Time `json:"last_miss,omitempty"`
	Why        string     `json:"why"` // the evidence in one line
}

// Heartbeat is the body of POST /v1/runners/heartbeat.
type Heartbeat struct {
	ID        string    `json:"id"`
	Name      string    `json:"name"`
	Where     string    `json:"where"`
	Serves    []string  `json:"serves"`
	Version   string    `json:"version"`
	StartedAt time.Time `json:"started_at"`
}

// Connection is one row of GET /v1/connections: a connection of town.yaml with the id of its
// agreement (connection-3), the commands recorded under it, and what the Doctor last saw of it.
type Connection struct {
	ID         string     `json:"id"`
	Name       string     `json:"name"`
	Tool       string     `json:"tool"`
	Target     string     `json:"target,omitempty"`
	Label      string     `json:"label,omitempty"`
	Agreement  string     `json:"agreement"`  // what a worker using it is told it may do
	Never      []string   `json:"never"`      // the commands the broker refuses
	Changes    string     `json:"changes"`    // what a change through it counts as: none, propose, finish
	Reads      []string   `json:"reads"`      // commands the overseer says only read, by their first words
	Namespaces []string   `json:"namespaces"` // kubectl: the namespaces it is held to; empty: any
	Runner     string     `json:"runner"`     // the runner that holds its login
	State      string     `json:"state"`      // active | revoked
	AgreedAt   time.Time  `json:"agreed_at"`
	RevokedAt  *time.Time `json:"revoked_at,omitempty"`
	Calls7d    int        `json:"calls_7d"`   // commands recorded under it in the last 7 days
	Refused7d  int        `json:"refused_7d"` // of those, refused by the broker
	LastCall   *time.Time `json:"last_call,omitempty"`
	Health     *Health    `json:"health,omitempty"` // nil until the Doctor has checked it
}

// Health is one check of the Doctor as it last went (its newest check record).
type Health struct {
	Section   string     `json:"section"` // town | connection
	Name      string     `json:"name"`
	OK        bool       `json:"ok"`
	Severity  string     `json:"severity,omitempty"` // of a failing check: broken | degraded
	Detail    string     `json:"detail"`
	Fix       string     `json:"fix,omitempty"`
	Repair    string     `json:"repair,omitempty"` // how the Doctor's own repair went: repaired | failed: <why>
	CheckedAt time.Time  `json:"checked_at"`
	OkAt      *time.Time `json:"ok_at,omitempty"`
}

// HealthReport is one run of the Doctor.
type HealthReport struct {
	ID       string    `json:"id,omitempty"` // its record, record-812
	At       time.Time `json:"at"`
	Cause    string    `json:"cause"` // hourly | asked | start | watch:<name>
	State    string    `json:"state"` // healthy | degraded | broken
	Checks   int       `json:"checks"`
	Failing  int       `json:"failing"`
	Repaired int       `json:"repaired"`
	Lines    []Health  `json:"lines"`
}

// HealthPage is GET /v1/health: the town's state, each check as it last went, and the last reports.
type HealthPage struct {
	State   string         `json:"state"` // healthy | degraded | broken | unknown
	At      *time.Time     `json:"at,omitempty"`
	Town    []Health       `json:"town"`
	Conns   []Health       `json:"connections"`
	Reports []HealthReport `json:"reports"`
}

// Reference is what the Documentation tab shows of the live town. Settings is the part of
// town.yaml that steers work, as YAML; a table's Columns are name and type as Postgres has them.
type Reference struct {
	Settings  string     `json:"settings"`
	Tables    []RefTable `json:"tables"`
	Types     []RefType  `json:"types"`
	Watches   []RefWatch `json:"watches"`
	Roles     []Role     `json:"roles"`
	Playbooks []Playbook `json:"playbooks"`
	// the Config tab: who runs on which model and what each model was used for today
	Agents []RefAgent `json:"agents"`
	Usage  []RefUsage `json:"usage"`
	// the Roles tab: what each kind of agent is told at every run (the overseer's own words for the
	// Mayor are the role mayor)
	Standing []Standing `json:"standing"`
	// each playbook's standing from the record (flow.Standing), and the last misses
	Levels []Level `json:"levels"`
	Misses []Miss  `json:"misses"`
}

// Standing is one kind of agent's standing instructions: its profile's model and limits as a run
// gets them (max_usd at most limits.run_usd), and the skill text the runner appends to its system
// prompt ("" when it gets none).
type Standing struct {
	Kind     string  `json:"kind"` // mayor | worker | theme
	Model    string  `json:"model"`
	MaxTurns int     `json:"max_turns"`
	MaxUSD   float64 `json:"max_usd"`
	Skill    string  `json:"skill"`
}

// RefAgent is who runs on which model, and where that is set.
type RefAgent struct{ Who, Model, Set string }

// RefUsage is one model's use by the Mayor or by workers today (UTC).
type RefUsage struct {
	Model, Who          string
	Runs                int
	TokensIn, TokensOut int64
	USD                 float64
}

// Playbook is a playbook node of Town knowledge (town.Playbook, as the API gives it).
type Playbook struct {
	ID       string `json:"id"`
	Title    string `json:"title"`
	Summary  string `json:"summary"`
	Text     string `json:"text"`
	Reviewed bool   `json:"reviewed"`
}

// Role is a live role of the town (town.Role, as the API gives it).
type Role struct {
	Name        string   `json:"name"`
	Version     int      `json:"version"`
	Short       string   `json:"short,omitempty"`
	About       string   `json:"about"`
	Connections []string `json:"connections,omitempty"`
	Model       string   `json:"model,omitempty"`
	Quiet       bool     `json:"quiet,omitempty"`
	Body        string   `json:"body"`
	// the Roles tab: workers that ran as it in the last 7 days, the last one, and its older versions
	Runs7d  int           `json:"runs_7d,omitempty"`
	LastRun *time.Time    `json:"last_run,omitempty"`
	Older   []RoleVersion `json:"older,omitempty"`
}

// RoleVersion is a retired version of a role.
type RoleVersion struct {
	Version int    `json:"version"`
	Body    string `json:"body"`
}

type RefTable struct {
	Name    string      `json:"name"` // schema.table
	Rows    int         `json:"rows"`
	Columns [][2]string `json:"columns"`
}

// RefType is a knowledge type and its JSON Schema, indented.
type RefType struct{ Name, Schema string }

// RefWatch is a watch's newest live version. Respond is text its author wrote: data.
type RefWatch struct {
	Name        string
	State       string
	Version     int
	EveryMin    float64
	Output      string
	Respond     string
	Connections string
	Short       string
}

// Runner is one runner as GET /v1/runners lists it: town.yaml's entry, its identity (state: invited,
// active, revoked; "" for a docker runner, which has none), what it holds, when it was last seen
// and the calls waiting for it.
type Runner struct {
	Name     string     `json:"name"`
	Where    string     `json:"where"` // local | docker | remote
	Serves   []string   `json:"serves"`
	Holds    []string   `json:"holds"` // the connections whose login it holds
	State    string     `json:"state,omitempty"`
	JoinedAt *time.Time `json:"joined_at,omitempty"`
	Seen     *time.Time `json:"seen,omitempty"`
	Waiting  int        `json:"waiting"` // calls handed to it and not yet claimed
}

// Invite is a registration token for one runner: shown once, single use, until Until.
type Invite struct {
	Runner string    `json:"runner"`
	Token  string    `json:"token"`
	Until  time.Time `json:"until"`
}

// Joined is a runner's credential, the answer to POST /v1/runners/join.
type Joined struct {
	Runner     string `json:"runner"`
	Credential string `json:"credential"`
}

// Holding is GET /v1/runners/self: what a runner holds, by connection, with each one's tool and
// context, so its machine knows what to log in to and how to run a call.
type Holding struct {
	Runner      string                    `json:"runner"`
	Where       string                    `json:"where"`
	Serves      []string                  `json:"serves"`
	Connections map[string]HeldConnection `json:"connections"`
}

// HeldConnection is one connection a runner holds.
type HeldConnection struct {
	Tool    string `json:"tool"`
	Context string `json:"context,omitempty"`
	Check   string `json:"check,omitempty"`
}
