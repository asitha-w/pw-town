package client

import (
	"cmp"
	"fmt"
	"net/url"
	"slices"
	"strings"
	"time"
)

// TownHall is GET /v1/townhall: what needs the overseer and what runs now. Title,
// Command and Kind fields are written by the core's code; Body, Last, ArgvHead, Summary, Title of a
// Thread and Recent.Text are data from agents, tools or clusters, labelled by Author where known.
type TownHall struct {
	At        time.Time   `json:"at"`
	Town      TownLine    `json:"town"`
	Attention []Attention `json:"attention"`
	Agents    Agents      `json:"agents"`
	Watches   WatchLane   `json:"watches"`
	Threads   []ThreadRow `json:"threads"`
	Recent    []Recent    `json:"recent"`
	// Investigations is the Investigations tab: waiting on you, running, the last 10 ended.
	Investigations []InvRow `json:"investigations"`
	// Residents are the Doctor, the theme filer, upkeep and the Mayor: the town's own standing work.
	Residents []Resident `json:"residents"`
}

// TownLine is the header and `pw status --line`.
type TownLine struct {
	Name     string   `json:"name"`
	Health   string   `json:"health"` // running | degraded | broken | stopped
	Stopped  bool     `json:"stopped"`
	Seen     int      `json:"runners_seen"`
	Runners  int      `json:"runners_configured"`
	TodayUSD float64  `json:"today_usd"`      // the cost the runs of today (UTC) reported: an estimate at API prices
	LimitUSD float64  `json:"limit_usd"`      // limits.town_day_usd
	Runs     int      `json:"runs_today"`     // agent runs that reported their use today
	Tokens   int64    `json:"tokens_today"`   // their tokens, in and out
	NeedYou  int      `json:"need_you"`       // attention rows that are blocked or broken
	Threads  int      `json:"threads_live"`   // the live Threads that are not standing
	Stop     *Stopped `json:"stop,omitempty"` // the kill switch, while it is on
}

// NoDayLimitUSD: a day limit at or over it stops nothing one engineer's town would spend, so the
// spend line does not print it (town.yaml cannot leave limits.town_day_usd unset).
const NoDayLimitUSD = 1000

// Spend is today's use as the header, pw now and pw status say it, only what the runs reported:
// the cost against the limit when they reported a cost, runs and tokens when they reported none.
func (t TownLine) Spend() string {
	switch {
	case t.Runs == 0:
		return "no agent run today"
	case t.TodayUSD <= 0:
		return fmt.Sprintf("%d agent runs, %d tokens today, no cost reported", t.Runs, t.Tokens)
	}
	usd := fmt.Sprintf("$%.2f", t.TodayUSD)
	if t.TodayUSD < 0.01 { // a few small-model runs: a cent would print as $0.00
		usd = fmt.Sprintf("$%.4f", t.TodayUSD)
	}
	if t.LimitUSD > 0 && t.LimitUSD < NoDayLimitUSD {
		usd += fmt.Sprintf(" of $%.2f", t.LimitUSD)
	}
	return fmt.Sprintf("%s today (%d agent runs)", usd, t.Runs)
}

// Attention is one row of Needs you, Problems or Notes.
type Attention struct {
	ID         string     `json:"id"`     // the inbox id, or "<problem>:<subject>"
	Source     string     `json:"source"` // inbox | problem
	Key        string     `json:"key"`    // the row's kind: inbox:approval:def/watch, problem:runner-missing, expired
	Severity   string     `json:"severity"`
	Title      string     `json:"title"`
	Body       string     `json:"body"`
	Author     string     `json:"author"`
	Command    string     `json:"command"`
	ByOverseer bool       `json:"by_overseer"`
	Thread     string     `json:"thread,omitempty"`
	Since      time.Time  `json:"since"`
	Expires    *time.Time `json:"expires,omitempty"`
	OnTimeout  string     `json:"on_timeout,omitempty"`
	// Kind is the inbox row's kind, or problem or expired; Subject is the inbox row's subject
	// (call:<id>, def:watch/<name>@<v>, inv:<id>, task:<id>, config:<n>, town).
	Kind          string `json:"kind"`
	Subject       string `json:"subject,omitempty"`
	Investigation string `json:"investigation,omitempty"`
	// Effect is what approving or acting does: more reach, reply, to read, repair. Asker is who asked, in the code's words.
	Effect string `json:"effect"`
	Asker  string `json:"asker,omitempty"`
	What   *What  `json:"what,omitempty"`
	// About is the title of the row's Thread (a finding's summary or the overseer's question), when
	// the Thread is not a standing one: what the row is about, as people read it.
	About string `json:"about,omitempty"`
	// Short is an inbox row's id (item-4); Ask and Link what it asks in one line and the pull
	// request a merge is about (inbox.Shows): text from its author, data.
	Short string `json:"short,omitempty"`
	Ask   string `json:"ask,omitempty"`
	Link  string `json:"link,omitempty"`
}

// What is the thing a Needs-you row asks about, in full: a watch to approve or a plan to confirm.
// Name, Version, Every and Connections come from code and town.yaml; Reason, Reads, Trial and Steps
// are data written by the asker (an agent or a script), shown quoted.
type What struct {
	Reason      string    `json:"reason,omitempty"` // a plan: why another round
	Name        string    `json:"name,omitempty"`   // a watch
	Version     int       `json:"version,omitempty"`
	Every       string    `json:"every,omitempty"`
	Output      string    `json:"output,omitempty"`
	Connections []string  `json:"connections,omitempty"` // empty: every connection of the town
	Reads       []string  `json:"reads,omitempty"`       // a watch: the lines of its script that run a tool
	Trial       string    `json:"trial,omitempty"`
	Steps       []InvStep `json:"steps,omitempty"` // a plan: the proposed round
}

// Agents is the agents lane: running and parked step tasks, investigations between
// steps, the Doctor.
type Agents struct {
	Running int        `json:"running"`
	Waiting int        `json:"waiting"`
	Queued  int        `json:"queued"` // agent workflows enqueued in DBOS
	Rows    []AgentRow `json:"rows"`
}

// AgentRow is a task (State running or parked) or an investigation with no live task (State is
// the town's work on its Thread: idle, investigating or waiting; Task empty).
type AgentRow struct {
	Short         string    `json:"short,omitempty"` // its id: run-<n> of the task, investigation-<n> of an investigation with none
	Task          string    `json:"task,omitempty"`
	Name          string    `json:"name,omitempty"` // <domain>-<goal>, the task's name as people read it
	Kind          string    `json:"kind"`           // step | mayor | investigation
	State         string    `json:"state"`
	Investigation string    `json:"investigation,omitempty"`
	Thread        string    `json:"thread,omitempty"`
	Step          string    `json:"step,omitempty"`
	Profile       string    `json:"profile,omitempty"`
	Runner        string    `json:"runner,omitempty"`
	Started       time.Time `json:"started"`
	Turns         int       `json:"turns"`
	CostUSD       float64   `json:"cost_usd"`
	Last          string    `json:"last,omitempty"`
	Quiet         bool      `json:"quiet"`
	WaitingOn     string    `json:"waiting_on,omitempty"` // the open inbox row a parked task waits on
	Title         string    `json:"title,omitempty"`      // the Thread's title: what the agent works on
}

// WatchLane is the lane of watches: the runs in flight, each watch's next tick, the queues and the
// runners.
type WatchLane struct {
	Running int            `json:"running"`
	Rows    []RunningWatch `json:"rows"`
	Next    []NextRun      `json:"next"`
	Queues  []QueueRow     `json:"queues"`
	Runners []RunnerRow    `json:"runners"`
}

// RunnerRow is one runner of town.yaml as the core last heard from it: attached while its
// heartbeat is under a minute old.
type RunnerRow struct {
	Name     string     `json:"name"`
	Where    string     `json:"where"` // local (your machine) | docker
	Serves   []string   `json:"serves"`
	Attached bool       `json:"attached"`
	LastSeen *time.Time `json:"last_seen,omitempty"`
	Started  *time.Time `json:"started,omitempty"`
	Version  string     `json:"version,omitempty"`
}

// RunningWatch is a run of a watch that is in flight.
type RunningWatch struct {
	Short   string    `json:"short,omitempty"` // run-<n>, once its task row exists
	ID      string    `json:"id"`
	Name    string    `json:"name"`  // the watch
	Run     string    `json:"run"`   // trial | tick
	State   string    `json:"state"` // running | waiting for a runner
	Started time.Time `json:"started"`
}

// NextRun is one thing on a schedule: a watch that is active or paused, a job, or the daily
// upkeep. Its state, its last run and its next; how late its last fire started (its newest fire
// record) and the commands that steer it now.
type NextRun struct {
	Name      string     `json:"name"`
	Kind      string     `json:"kind"`                 // watch | job | upkeep
	At        time.Time  `json:"at"`                   // zero while it has no next run (paused)
	State     string     `json:"state"`                // active | paused | backoff | waiting
	EveryMin  int        `json:"every_min"`            // a watch's interval
	Cron      string     `json:"cron,omitempty"`       // a job's or upkeep's schedule
	Last      *time.Time `json:"last,omitempty"`       // the last run; nil before the first
	Short     string     `json:"short"`                // watch-<n>, the watch's id
	WaitingOn string     `json:"waiting_on,omitempty"` // state waiting: the connection it could not reach
	Failures  int        `json:"failures,omitempty"`   // state backoff: the runs that failed in a row
	Paused    *Paused    `json:"paused,omitempty"`     // state paused: who paused it, when, why, as recorded
	LateMs    *int64     `json:"late_ms,omitempty"`
	Controls  []Control  `json:"controls,omitempty"`
}

// Paused is the record of a pause (pw watch|job pause, which only your session may send): when,
// and the reason given, if any.
type Paused struct {
	At   time.Time `json:"at"`
	Note string    `json:"note,omitempty"`
}

// IDRef is GET /v1/id/{id}: what an id the town issued (run-12, watch-3, item-4) names. Ref is the
// task id, the definition's or the connection's name, the investigation id or the inbox item's id.
type IDRef struct {
	ID   string `json:"id"`
	Kind string `json:"kind"` // run | watch | role | job | connection | item | investigation
	Ref  string `json:"ref"`
}

// QueueRow is a queue with work waiting or running.
type QueueRow struct {
	Name    string `json:"name"`
	Waiting int    `json:"waiting"`
	Running int    `json:"running"`
	OldestS int    `json:"oldest_s"`
}

// ThreadRow is a Thread as the page lists it: State is live or gone (where its finding is), Seen the
// overseer's mark, Work what the town is doing on it.
type ThreadRow struct {
	ID            string    `json:"id"`
	Title         string    `json:"title"`
	State         string    `json:"state"` // live | gone
	Seen          bool      `json:"seen"`
	Work          string    `json:"work"` // idle | investigating | waiting
	Watch         string    `json:"watch,omitempty"`
	Key           string    `json:"key"`
	Summary       string    `json:"summary,omitempty"`
	Findings      int       `json:"findings"`
	Grouped       *int      `json:"grouped,omitempty"`
	Opened        time.Time `json:"opened"`
	Investigation string    `json:"investigation,omitempty"`
	Standing      bool      `json:"standing"`
	Theme         string    `json:"theme,omitempty"` // empty: not filed yet
	NeedsYou      bool      `json:"needs_you"`       // an open inbox item under it waits on the overseer
}

// ThemeGroup is the open threads of one theme, as pw now and the page list them.
type ThemeGroup struct {
	Theme    string      `json:"theme"` // empty: the threads not filed yet
	NeedsYou int         `json:"needs_you"`
	Threads  []ThreadRow `json:"threads"`
}

// Themes groups threads by theme: the groups that need the overseer first (most first), then the
// filed before the not yet filed, then the largest, then by name.
func Themes(rows []ThreadRow) []ThemeGroup {
	var out []ThemeGroup
	at := map[string]int{}
	for _, r := range rows {
		i, ok := at[r.Theme]
		if !ok {
			i, at[r.Theme] = len(out), len(out)
			out = append(out, ThemeGroup{Theme: r.Theme})
		}
		out[i].Threads = append(out[i].Threads, r)
		if r.NeedsYou {
			out[i].NeedsYou++
		}
	}
	filed := func(g ThemeGroup) int { return min(len(g.Theme), 1) }
	slices.SortStableFunc(out, func(a, b ThemeGroup) int {
		return cmp.Or(cmp.Compare(b.NeedsYou, a.NeedsYou), cmp.Compare(filed(b), filed(a)),
			cmp.Compare(len(b.Threads), len(a.Threads)), strings.Compare(a.Theme, b.Theme))
	})
	return out
}

// Recent is one line of Just happened.
type Recent struct {
	At     time.Time `json:"at"`
	Kind   string    `json:"kind"` // finding | gone | answered | unanswered | stopped | seen | approved
	Text   string    `json:"text"`
	Author string    `json:"author,omitempty"`
	Thread string    `json:"thread,omitempty"`
}

// ThreadPage is what the Thread page shows: the Thread, its latest investigations' work logs
// (findings, plans, steps, calls, answers) and its inbox rows.
type ThreadPage struct {
	Thread         ThreadRow   `json:"thread"`
	Answer         string      `json:"answer,omitempty"`
	AnsweredBy     string      `json:"answered_by,omitempty"`
	Investigations []WorkLog   `json:"investigations"`
	Inbox          []InboxLine `json:"inbox"`
	Runs           []WatchRun  `json:"runs,omitempty"` // a watch's own Thread: the runs its history keeps
	Trace          Trace       `json:"trace"`
}

// Trace is the run trace of a Thread: the workflows DBOS ran for it and those that led there,
// as a tree in Rows (each with its depth), oldest first. Old is set when the Thread has
// investigations but DBOS's history no longer holds their workflows: the page then shows only the
// town's record.
type Trace struct {
	Rows  []TraceRow `json:"rows"`
	Old   bool       `json:"old,omitempty"`
	Older int        `json:"older,omitempty"` // the Thread's workflows older than the newest shown, not read
	Kept  int        `json:"kept_days"`       // limits.history_days: how long DBOS keeps a finished run, its input with it
}

// TraceRow is one workflow of a trace. Waiting says what a workflow that has not ended waits on;
// FiresAt is when a delayed one (a later look) starts.
type TraceRow struct {
	Depth    int         `json:"depth"`
	ID       string      `json:"id"`
	Name     string      `json:"name"`
	Status   string      `json:"status"`
	Queue    string      `json:"queue,omitempty"`
	Runner   string      `json:"runner,omitempty"`
	Start    time.Time   `json:"start"`
	Ms       int64       `json:"ms"` // its run, or so far while it runs
	Waiting  string      `json:"waiting,omitempty"`
	FiresAt  *time.Time  `json:"fires_at,omitempty"`
	Controls []Control   `json:"controls,omitempty"` // the commands that steer it now
	Units    []TraceUnit `json:"units,omitempty"`
	Given    *Given      `json:"given,omitempty"` // an agent run: what it started with
}

// Given is what one agent run started with, read from its agent workflow's recorded input (never
// rebuilt). Role, its version and the playbook are the ones its prompt names; the prompt is as sent.
type Given struct {
	Task        string   `json:"task"`
	Kind        string   `json:"kind"` // mayor | worker | theme
	Profile     string   `json:"profile"`
	Model       string   `json:"model"`
	MaxTurns    int      `json:"max_turns"`
	MaxUSD      float64  `json:"max_usd"`
	Role        string   `json:"role,omitempty"`
	RoleVersion int      `json:"role_version,omitempty"`
	Playbook    string   `json:"playbook,omitempty"`
	Uses        []string `json:"uses,omitempty"`
	Prompt      string   `json:"prompt"`
}

// TraceUnit is one unit run of a workflow (its town.record record) and the recorded steps it
// spans; Name "" holds the steps outside any unit, and the steps of a unit still under way.
type TraceUnit struct {
	Name    string      `json:"name"`
	Outcome string      `json:"outcome,omitempty"`
	Kind    string      `json:"role,omitempty"` // an agent unit's kind: worker or mayor
	Profile string      `json:"profile,omitempty"`
	USD     float64     `json:"usd,omitempty"`
	Ms      int64       `json:"ms"`
	Steps   []TraceStep `json:"steps"`
}

// TraceStep is one step DBOS recorded.
type TraceStep struct {
	ID    int       `json:"id"`
	Name  string    `json:"name"`
	Start time.Time `json:"start"`
	Ms    int64     `json:"ms"`
	Error bool      `json:"error,omitempty"`
}

// WatchRun is one run of a watch: Output and Error are what the script printed, as data.
type WatchRun struct {
	ID       string    `json:"id"`
	Kind     string    `json:"kind"` // tick | trial
	At       time.Time `json:"at"`
	OK       bool      `json:"ok"`
	Findings int       `json:"findings"`
	Opened   int       `json:"opened"`
	Resolved int       `json:"resolved"`
	Error    string    `json:"error,omitempty"`
	Output   string    `json:"output,omitempty"`
}

// InboxLine is one inbox row of a Thread, open or closed.
type InboxLine struct {
	ID, Kind, State, Title, Body, Author, Command string
	Short, Ask                                    string // its item-<n> and what it asks (inbox.Shows)
	At                                            time.Time
	Reply, RepliedBy                              string
}

// InvStep is one step of an investigation's plan as the Investigations tab shows it. ID, Do and
// State come from code; Text (a prompt, a command, a question, or a running step's last command)
// is data from an agent.
type InvStep struct {
	ID      string    `json:"id"`
	Name    string    `json:"name,omitempty"` // an agent step's <domain>-<goal>
	Do      string    `json:"do"`             // agent | command | ask | mayor
	State   string    `json:"state"`          // pending | queued | running | parked | done | failed | skipped | proposed
	Since   time.Time `json:"since,omitzero"`
	Text    string    `json:"text,omitempty"`
	Note    string    `json:"note,omitempty"`   // a failure's reason, a refused call's rule
	Task    string    `json:"task,omitempty"`   // what the step was asked: the prompt, the command, the question
	Result  string    `json:"result,omitempty"` // what came back, raw: a finding with its evidence, a command's output
	Current bool      `json:"current"`
	// Role is the step's role (a Mayor turn: mayor); Ended, Finding (the result's one line) and
	// CostUSD are the step's latest run.
	Role    string    `json:"role,omitempty"`
	Ended   time.Time `json:"ended,omitzero"`
	Finding string    `json:"finding,omitempty"`
	CostUSD float64   `json:"cost_usd,omitempty"`
	Model   string    `json:"model,omitempty"` // the model the run reported, once it ended
}

// InvRow is one investigation on the Investigations tab: waiting on you, running, or among the
// last ten ended. Goal and ThreadTitle are data; Steps are the latest plan's, in plan order, plus
// the Mayor's latest turn; Proposed is a round the Mayor proposed that you have not confirmed.
type InvRow struct {
	Short       string     `json:"short,omitempty"` // investigation-<n>
	ID          string     `json:"id"`
	Thread      string     `json:"thread"`
	ThreadTitle string     `json:"thread_title"`
	Goal        string     `json:"goal"`
	StartedBy   string     `json:"started_by"`
	Route       string     `json:"route"` // responder | mayor, or empty before a plan
	Group       string     `json:"group"` // waiting | running | ended
	Outcome     string     `json:"outcome,omitempty"`
	Answer      string     `json:"answer,omitempty"`
	Waiting     []string   `json:"waiting"` // the open inbox rows for you: "<id> <kind>"
	Round       int        `json:"round"`
	MaxRounds   int        `json:"max_rounds"`
	CostUSD     float64    `json:"cost_usd"`
	LimitUSD    float64    `json:"limit_usd"`
	Created     time.Time  `json:"created"`
	Closed      *time.Time `json:"closed,omitempty"`
	Steps       []InvStep  `json:"steps"`
	Proposed    []InvStep  `json:"proposed,omitempty"`
	ProposedWhy string     `json:"proposed_why,omitempty"`
}

// Workflows is the Health tab's folded Workflows and queues section and its Last failures: the eight workflows, the
// queues and the runners of town.yaml that serve them, and the workflows that failed last.
type Workflows struct {
	Workflows []WorkflowRow `json:"workflows"`
	Queues    []QueueRow    `json:"queues"`
	Runners   []RunnerRow   `json:"runners"` // name, where and serves only
	Failures  []FailureRow  `json:"failures"`
}

// WorkflowRow is one workflow name: queued (or delayed), running, of those running the ones waiting
// on a person, and of the last day those that ended done, cancelled (pw stop cancels the work it
// ends) and failed (in an error).
type WorkflowRow struct {
	Name                                             string
	Queued, Running, Person, Done, Cancelled, Failed int
}

// Stopped is the kill switch: who set it and since when; All also refuses the session's own calls.
type Stopped struct {
	By    string    `json:"by"`
	Since time.Time `json:"since"`
	All   bool      `json:"all"`
}

// Resident is one of the town's standing residents as the Activity tab lists them: what it is
// (a model, or "no AI"), what starts it, its last run and result as the town recorded them (nil and
// "" where nothing is), and its next run: a time, or When, the words for one it does not schedule.
type Resident struct {
	Name, What, Starts string
	Last, Next         *time.Time
	Result, When       string
}

// FailureRow is a workflow that ended in an error, with the Thread whose trace shows it.
type FailureRow struct {
	ID, Name, Thread, Error string
	At                      time.Time
}

// Control is a command that steers a run or a schedule in its current state, as the page shows it:
// the pw command (the session's token; the page itself only reads) and the API call it makes.
type Control struct {
	Name string `json:"name"` // stop | reinvestigate | fire | pause | resume
	Cmd  string `json:"cmd"`
	Path string `json:"path"` // POST
}

// StopControl ends a running investigation, or cancels the later look an ended one waits on.
func StopControl(inv string) Control {
	return Control{"stop", "pw work stop " + inv, "/v1/investigations/" + url.PathEscape(inv) + "/stop"}
}

// ReinvestigateControl, on a Thread whose investigation failed, resumes it from its record.
func ReinvestigateControl(threadID string) Control {
	return Control{"reinvestigate", "pw thread reinvestigate " + threadID, "/v1/threads/" + url.PathEscape(threadID) + "/reinvestigate"}
}

// DefControl is fire, pause or resume of a watch's or a job's schedule.
func DefControl(verb, kind, name string) Control {
	return Control{verb, "pw " + kind + " " + verb + " " + name, "/v1/defs/" + kind + "/" + url.PathEscape(name) + "/" + verb}
}

// Trends is the Trends tab: figures from town.record by day and by week, each with the one SQL
// statement that gives it, and the figures the records cannot give.
type Trends struct {
	Figures []TrendFigure `json:"figures"`
	Left    []TrendLeft   `json:"left"`
}

// TrendFigure is one figure: its columns (one, named for the number, when it has no groups), a row
// per day and per week, newest first, "-" where there is no number. Aspect is the side of the town
// it shows, Form how its number is written (usd, ms, pct, int, num) and Chart how it is drawn: bars
// when its columns add up to a whole, lines when they do not.
type TrendFigure struct {
	Key    string     `json:"key"`
	Title  string     `json:"title"`
	About  string     `json:"about"`
	Aspect string     `json:"aspect"`
	Form   string     `json:"form"`
	Chart  string     `json:"chart"`
	SQL    string     `json:"sql"`
	Cols   []string   `json:"cols"`
	Days   []TrendRow `json:"days"`
	Weeks  []TrendRow `json:"weeks"`
}

// TrendRow is one period: the day or the week's Monday it starts on, and a cell per column: as the
// tab writes it, and as the number itself (nil for none).
type TrendRow struct {
	From  string     `json:"from"`
	Cells []string   `json:"cells"`
	Nums  []*float64 `json:"nums"`
}

// TrendLeft is a figure left out and what record or label it would need.
type TrendLeft struct {
	Figure string `json:"figure"`
	Needs  string `json:"needs"`
}
