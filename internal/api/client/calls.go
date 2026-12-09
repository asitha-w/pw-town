package client

import (
	"time"
)

// Call is a town.tool_calls row: one command run with a connection, or stopped by its never list.
type Call struct {
	ID         string    `json:"id"`
	AskedBy    string    `json:"asked_by"`
	AskedKind  string    `json:"asked_kind"`
	Connection string    `json:"connection,omitempty"`
	Tool       string    `json:"tool,omitempty"`
	Argv       []string  `json:"argv,omitempty"`
	Reason     string    `json:"reason,omitempty"`
	Decision   string    `json:"decision"` // allowed | refused
	Rule       string    `json:"rule,omitempty"`
	ExitCode   *int      `json:"exit_code,omitempty"`
	Stdout     string    `json:"stdout"`
	Stderr     string    `json:"stderr"`
	StartedAt  time.Time `json:"started_at"`
	EndedAt    time.Time `json:"ended_at"`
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

// RanCommand is one Bash command of a worker that runs with the overseer's shell, as its hook
// reports it: after it ran, or when a connection's never list stopped it (Never is the entry).
type RanCommand struct {
	ID      string `json:"id"`
	Command string `json:"command"`
	Stdout  string `json:"stdout,omitempty"`
	Never   string `json:"never,omitempty"`
	// set by pw x and the Doctor, which run as a connection the caller named
	Connection string `json:"connection,omitempty"`
	Stderr     string `json:"stderr,omitempty"`
	ExitCode   *int   `json:"exit_code,omitempty"`
	Reason     string `json:"reason,omitempty"`
}

// Connection is one row of GET /v1/connections: a connection of town.yaml with the id of its
// agreement (C3), the commands recorded under it, and what the Doctor last saw of it.
type Connection struct {
	ID        string     `json:"id"`
	Name      string     `json:"name"`
	Tool      string     `json:"tool"`
	Target    string     `json:"target,omitempty"`
	Label     string     `json:"label,omitempty"`
	Agreement string     `json:"agreement"` // what a worker using it is told it may do
	Never     []string   `json:"never"`     // the commands the worker's hook stops
	State     string     `json:"state"`     // active | revoked
	AgreedAt  time.Time  `json:"agreed_at"`
	RevokedAt *time.Time `json:"revoked_at,omitempty"`
	Calls7d   int        `json:"calls_7d"`   // commands recorded under it in the last 7 days
	Refused7d int        `json:"refused_7d"` // of those, stopped by the never list
	LastCall  *time.Time `json:"last_call,omitempty"`
	Health    *Health    `json:"health,omitempty"` // nil until the Doctor has checked it
}

// Health is one check of the Doctor as it last went (a town.health row).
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
	ID       string    `json:"id,omitempty"` // H12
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
