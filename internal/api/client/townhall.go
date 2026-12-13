package client

import (
	"cmp"
	"encoding/json"
	"fmt"
	"net/url"
	"time"
)

// Hall is GET /v1/townhall: what needs the overseer and what runs now, as the page and pw now read
// it. Names, ids, states and commands come from the core's code; a question, a title, a goal, an
// answer and a run's last command are data from agents, watches and people.
type Hall struct {
	At        time.Time  `json:"at"`
	Town      TownLine   `json:"town"`
	Inbox     []Item     `json:"inbox"`
	Problems  []Problem  `json:"problems"`
	Residents []Resident `json:"residents"`
	Works     []WorkRow  `json:"works"`
	Schedules []Schedule `json:"schedules"`
	Settled   []Settled  `json:"settled"`   // findings answered and printed again unchanged: no Work
	Finished  []Finished `json:"finished"`  // the last Works that ended, newest first
	Kept      int        `json:"kept_days"` // limits.history_days: how long DBOS keeps a finished Work's runs
}

// TownLine is the header and the top of pw now (all of pw now --line).
type TownLine struct {
	Name     string   `json:"name"`
	Health   string   `json:"health"` // running | degraded | broken | stopped
	Seen     int      `json:"runners_seen"`
	Runners  int      `json:"runners_configured"`
	TodayUSD float64  `json:"today_usd"`    // the cost the runs of today (UTC) reported: an estimate at API prices
	LimitUSD float64  `json:"limit_usd"`    // limits.town_day_usd
	Runs     int      `json:"runs_today"`   // agent runs that reported their use today
	Tokens   int64    `json:"tokens_today"` // their tokens, in and out
	NeedYou  int      `json:"need_you"`     // open items: what waits on the overseer's answer (a problem is trouble)
	Works    int      `json:"works_live"`
	Stop     *Stopped `json:"stop,omitempty"` // the kill switch, while it is on
}

// NoDayLimitUSD: a day limit at or over it stops nothing one engineer's town would spend, so the
// spend line does not print it (town.yaml cannot leave limits.town_day_usd unset).
const NoDayLimitUSD = 1000

// Spend is today's use as the header and pw now say it, only what the runs reported:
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

// SpendState is "over" at or past the day limit, "warn" from 80% of it, else "".
func (t TownLine) SpendState() string {
	switch {
	case t.LimitUSD > 0 && t.TodayUSD >= t.LimitUSD:
		return "over"
	case t.LimitUSD > 0 && t.TodayUSD >= 0.8*t.LimitUSD:
		return "warn"
	}
	return ""
}

// Item is an open wait as the inbox shows it: the wait, what waits (work-7, or the proposal of a
// definition) with its title, and the exact commands that answer it: one per option, or one with
// the overseer's words.
type Item struct {
	Wait
	WorkID  string   `json:"work_id"`
	Title   string   `json:"title"`
	Replies []string `json:"replies"`
}

// Problem is one of the core's problems as the page shows it.
type Problem struct {
	ID       string    `json:"id"`
	Subject  string    `json:"subject"`
	Severity string    `json:"severity"` // broken | degraded | note
	Title    string    `json:"title"`
	Evidence string    `json:"evidence"`
	Fix      string    `json:"fix"`
	Since    time.Time `json:"since,omitzero"`
}

// WorkRow is a Work as the Activity tab, its page and pw now show it, read from its row: its state
// (phase, round, goal, plan, answer so far, news, what was said to it), its spend from its cost
// records, its open waits and the runs it has going.
type WorkRow struct {
	ID        string     `json:"id"`  // work-7
	Ref       string     `json:"ref"` // its workflow id
	Key       string     `json:"key"`
	Title     string     `json:"title"`
	Theme     string     `json:"theme"`
	Source    string     `json:"source"`
	Watch     string     `json:"watch,omitempty"`
	Phase     string     `json:"phase"`
	Round     int        `json:"round"`
	SpentUSD  float64    `json:"spent_usd"`
	Goal      string     `json:"goal"`
	Answer    string     `json:"answer,omitempty"`
	By        string     `json:"by,omitempty"`
	Later     string     `json:"later,omitempty"`
	News      *WorkNews  `json:"news,omitempty"`
	Follow    *Follow    `json:"follow,omitempty"`    // what it waits on after its answer
	CameBack  string     `json:"came_back,omitempty"` // the Work of its key that ended verified before it
	Citizen   bool       `json:"citizen,omitempty"`   // it runs as a citizen (docs/design/citizens.md)
	Level     *Level     `json:"level,omitempty"`     // its playbook, the version and the level it stands at, or why it is at look
	Said      []Said     `json:"said,omitempty"`
	Plan      []PlanStep `json:"plan,omitempty"`
	Waits     []Item     `json:"waits,omitempty"`
	Runs      []RunRow   `json:"runs,omitempty"`
	StartedAt time.Time  `json:"started_at"`
}

// Follow is what a Work follows after its answer (docs/design/following-through.md): What is
// pull-request (State OPEN, MERGED or CLOSED), after-merge, finding or verify (Landed merged or
// changed).
type Follow struct {
	What        string     `json:"what"`
	PullRequest string     `json:"pull_request,omitempty"` // owner/name#n
	Repo        string     `json:"repo,omitempty"`
	Number      int        `json:"number,omitempty"`
	URL         string     `json:"url,omitempty"`
	State       string     `json:"state,omitempty"`
	Landed      string     `json:"landed,omitempty"`
	Command     string     `json:"command,omitempty"` // the verify read and what it should show
	Since       *time.Time `json:"since,omitempty"`
	CheckedAt   *time.Time `json:"checked_at,omitempty"`
}

// Words is what the Work waits on, in plain words: "waiting for pull request 12 on o/shop to merge,
// checked 4 minutes ago".
func (f Follow) Words(now time.Time) string {
	checked := ""
	if f.CheckedAt != nil {
		checked = ", checked " + Ago(now.Sub(*f.CheckedAt))
	}
	switch f.What {
	case "pull-request":
		return fmt.Sprintf("waiting for pull request %d on %s to merge%s", f.Number, f.Repo, checked)
	case "after-merge":
		return "merged, running the step that comes after the merge"
	case "finding":
		return f.Landed + ", waiting for the finding to clear"
	case "verify":
		return fmt.Sprintf("%s, waiting for %s%s", f.Landed, f.Command, checked)
	}
	return ""
}

// Ago is a past duration in plain words: "just now", "4 minutes ago", "3 hours ago", "2 days ago".
func Ago(d time.Duration) string {
	n, unit := int(d/time.Minute), "minute"
	switch {
	case d < time.Minute:
		return "just now"
	case d >= 48*time.Hour:
		n, unit = int(d/(24*time.Hour)), "day"
	case d >= 2*time.Hour:
		n, unit = int(d/time.Hour), "hour"
	}
	if n != 1 {
		unit += "s"
	}
	return fmt.Sprintf("%d %s ago", n, unit)
}

// Settled is a watch's finding whose last Work answered it while it was still there: while the
// watch prints it with the same details it starts no Work. pw again on the Work starts one.
type Settled struct {
	Key    string    `json:"key"`
	Watch  string    `json:"watch"`
	Work   string    `json:"work"` // work-7
	Ref    string    `json:"ref"`  // its workflow id
	Answer string    `json:"answer"`
	At     time.Time `json:"at"`
	SeenAt time.Time `json:"seen_at"` // the last run that printed it
	Seen   int       `json:"seen"`    // runs that printed it since
}

// WorkNews is what the Work's watch last said of its finding.
type WorkNews struct {
	Seen    int    `json:"seen"`
	State   string `json:"state"`
	Summary string `json:"summary,omitempty"`
	Run     string `json:"run,omitempty"`
}

// Said is what the overseer said to a Work (pw say).
type Said struct {
	Text string    `json:"text"`
	At   time.Time `json:"at"`
}

// PlanStep is one step of a Work's plan: Text is its prompt or question, as the Mayor wrote it.
type PlanStep struct {
	ID   string `json:"id"`
	Name string `json:"name,omitempty"`
	Do   string `json:"do"`
	Role string `json:"role,omitempty"`
	Text string `json:"text,omitempty"`
}

// RunRow is one run of a Work: while it runs, its progress from the Work's row; on the Work's page,
// its DBOS workflow too (what it was given, what it found, its steps) and its cost and tool calls
// from town.record.
type RunRow struct {
	ID      string    `json:"id"`  // run-12
	Ref     string    `json:"ref"` // its workflow id
	Step    string    `json:"step,omitempty"`
	Name    string    `json:"name,omitempty"`
	Profile string    `json:"profile,omitempty"`
	Kind    string    `json:"kind,omitempty"` // worker | mayor
	Status  string    `json:"status"`         // queued | running | done | failed | cancelled
	Runner  string    `json:"runner,omitempty"`
	Started time.Time `json:"started"`
	Ended   time.Time `json:"ended,omitzero"`
	Turns   int       `json:"turns,omitempty"`
	CostUSD float64   `json:"cost_usd,omitempty"`
	Last    string    `json:"last,omitempty"` // its last command, while it runs
	Quiet   bool      `json:"quiet,omitempty"`
	Outcome string    `json:"outcome,omitempty"` // result | failed | parked
	Found   string    `json:"found,omitempty"`   // its finding, or why it failed, masked
	Given   *Given    `json:"given,omitempty"`
	Steps   []RunStep `json:"steps,omitempty"`
	Calls   []CallRow `json:"calls,omitempty"`
}

// RunStep is one step DBOS recorded of a workflow.
type RunStep struct {
	ID    int       `json:"id"`
	Name  string    `json:"name"`
	Start time.Time `json:"start"`
	Ms    int64     `json:"ms"`
	Error string    `json:"error,omitempty"`
}

// CallRow is one call through the door, from its call record, as the page shows it; Command,
// Output, Reason and Rule are masked. Waiting: the runner it waits for, while it does.
type CallRow struct {
	ID         string    `json:"id"` // record-812
	At         time.Time `json:"at"`
	Tool       string    `json:"tool"`
	Command    string    `json:"command"`
	Connection string    `json:"connection,omitempty"`
	Exit       int       `json:"exit_code"`
	Output     string    `json:"output,omitempty"`
	Work       string    `json:"work,omitempty"` // work-7
	Ref        string    `json:"ref,omitempty"`  // the Work's workflow id
	Run        string    `json:"run,omitempty"`  // run-12
	By         string    `json:"by"`
	State      string    `json:"state"`
	Change     string    `json:"change,omitempty"`
	Needs      string    `json:"needs,omitempty"` // what a change through the connection counts as
	Level      string    `json:"level,omitempty"`
	Leave      string    `json:"leave,omitempty"` // the item whose yes carried it
	Runner     string    `json:"runner,omitempty"`
	Rule       string    `json:"rule,omitempty"`
	Reason     string    `json:"reason,omitempty"`
	Waiting    string    `json:"waiting,omitempty"`
}

// Miss is a record that counts against a playbook version: a miss record, or pw again.
type Miss struct {
	At       time.Time `json:"at"`
	Name     string    `json:"name"`
	Work     string    `json:"work,omitempty"` // work-7
	Ref      string    `json:"ref"`
	Playbook string    `json:"playbook"`
	Version  string    `json:"version"`
}

// Finished is a Work that ended, from its record of kind work.
type Finished struct {
	ID          string    `json:"id,omitempty"` // work-7, while the town keeps the id
	Ref         string    `json:"ref"`
	Record      string    `json:"record"` // record-812
	Key         string    `json:"key"`
	Title       string    `json:"title,omitempty"`
	At          time.Time `json:"at"`
	Outcome     string    `json:"outcome"` // answered | verified | unanswered | stopped
	Reason      string    `json:"reason,omitempty"`
	Closed      string    `json:"closed,omitempty"` // how what followed the answer ended: done, gone, shown, unmerged, unverified, no-reply
	Source      string    `json:"source"`
	Watch       string    `json:"watch,omitempty"`
	Rounds      int       `json:"rounds"`
	CostUSD     float64   `json:"cost_usd"`
	Node        string    `json:"node,omitempty"` // work/work-7, when it exists
	Playbook    string    `json:"playbook,omitempty"`
	Version     string    `json:"version,omitempty"`
	Help        string    `json:"help,omitempty"`
	Citizen     bool      `json:"citizen,omitempty"`
	Changed     bool      `json:"changed,omitempty"`
	PullRequest string    `json:"pull_request,omitempty"`
	Level       string    `json:"level,omitempty"` // look, propose or finish: the level it ran at
}

// WorkPage is GET /v1/work/{id}: one Work, live or finished. A live Work has its row; a finished
// one its record and its knowledge node; either has its runs while DBOS keeps them, and its story.
type WorkPage struct {
	Work     WorkRow     `json:"work"`
	Live     bool        `json:"live"`
	Record   *Finished   `json:"record,omitempty"`
	Node     string      `json:"node,omitempty"`      // its knowledge node, when it exists
	NodeText string      `json:"node_text,omitempty"` // the node as pw know describe shows it
	Runs     []RunRow    `json:"runs"`
	Story    []StoryLine `json:"story"`
	Calls    []CallRow   `json:"calls"` // every call of the Work, its runs' and its own reads while following
	Kept     int         `json:"kept_days"`
	Pruned   bool        `json:"pruned,omitempty"` // DBOS no longer holds the Work's workflow
}

// RunPage is GET /v1/runs/{id}: one agent run and the Work (work-7) it is a run of.
type RunPage struct {
	Work string `json:"work"`
	Run  RunRow `json:"run"`
}

// Record is GET /v1/records/{id}: one record of town.record, its body masked.
type Record struct {
	ID       string          `json:"id"` // record-812
	At       time.Time       `json:"at"`
	Kind     string          `json:"kind"`
	Name     string          `json:"name"`
	Work     string          `json:"work,omitempty"` // work-7, or its workflow id once the id is gone
	Run      string          `json:"run,omitempty"`  // run-12, or the workflow it happened in
	Labels   json.RawMessage `json:"labels"`
	Measures json.RawMessage `json:"measures"`
	Body     json.RawMessage `json:"body"`
}

// StoryLine is one thing that happened to a Work, in the order it happened: What is a word from
// code (start, unit names, asked, replied, said, finished); Text is data, masked.
type StoryLine struct {
	At   time.Time `json:"at"`
	What string    `json:"what"`
	Ref  string    `json:"ref,omitempty"` // run-12, item-4
	Text string    `json:"text"`
	USD  float64   `json:"usd,omitempty"`
}

// Schedule is a watch's or a job's schedule (or upkeep's) as the Activity tab lists it.
type Schedule struct {
	ID        string     `json:"id,omitempty"` // watch-3, job-1
	Name      string     `json:"name"`
	Kind      string     `json:"kind"` // watch | job | upkeep
	Every     string     `json:"every"`
	State     string     `json:"state"` // active | paused | backoff | waiting
	Paused    *Paused    `json:"paused,omitempty"`
	Last      *time.Time `json:"last,omitempty"`
	LastError string     `json:"last_error,omitempty"`
	Next      time.Time  `json:"next,omitzero"`
	Failures  int        `json:"failures,omitempty"`
	DelayS    int        `json:"delay_s,omitempty"`
	WaitingOn string     `json:"waiting_on,omitempty"` // the connection its last run could not reach
	LiveWorks int        `json:"live_works"`
	Controls  []Control  `json:"controls,omitempty"`
}

// Paused is the record of a pause (pw pause): when, and the reason given, if any.
type Paused struct {
	At   time.Time `json:"at"`
	Note string    `json:"note,omitempty"`
}

// DefRow is a version of a watch or a job on the Definitions tab: its state, its trial (a watch)
// and the item its proposal waits on.
type DefRow struct {
	ID       string    `json:"id,omitempty"`
	Kind     string    `json:"kind"`
	Name     string    `json:"name"`
	Version  int       `json:"version"`
	State    string    `json:"state"`
	By       string    `json:"by"`
	At       time.Time `json:"at"`
	Body     string    `json:"body"`
	Trial    string    `json:"trial,omitempty"` // a watch's trial, in a line
	Proposal *Item     `json:"proposal,omitempty"`
}

// Resident is one of the town's standing residents: the Mayor, the Doctor and upkeep. Alive says
// whether it is up now, Schedule what starts it, Last and Result what the town recorded of its last run.
type Resident struct {
	Name     string     `json:"name"`
	What     string     `json:"what"` // a model, or "no AI"
	Alive    bool       `json:"alive"`
	Schedule string     `json:"schedule"`
	Last     *time.Time `json:"last,omitempty"`
	Result   string     `json:"result,omitempty"`
	Next     *time.Time `json:"next,omitempty"`
}

// IDRef is GET /v1/id/{id}: what an id the town issued (run-12, watch-3, item-4) names.
type IDRef struct {
	ID   string `json:"id"`
	Kind string `json:"kind"` // run | watch | role | job | connection | item | work
	Ref  string `json:"ref"`
}

// QueueRow is a queue with work waiting or running.
type QueueRow struct {
	Name    string `json:"name"`
	Waiting int    `json:"waiting"`
	Running int    `json:"running"`
	OldestS int    `json:"oldest_s"`
}

// Given is what one agent run started with, read from its agent workflow's recorded input (never
// rebuilt). Role, its version and the playbook are the ones its prompt names; the prompt is as
// sent, masked.
type Given struct {
	Run         string   `json:"run"`
	Kind        string   `json:"kind"` // mayor | worker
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

// Workflows is the Health tab's Workflows and queues and its Last failures.
type Workflows struct {
	Workflows []WorkflowRow `json:"workflows"`
	Queues    []QueueRow    `json:"queues"`
	Failures  []FailureRow  `json:"failures"`
}

// WorkflowRow is one workflow name: queued (or delayed), running, of those running the ones waiting
// on a person, and of the last day those that ended done, cancelled and failed.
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

// FailureRow is a workflow that ended in an error, with the Work it was part of.
type FailureRow struct {
	ID, Name, Work, Error string
	At                    time.Time
}

// Control is a command that steers a schedule in its current state, as the page shows it: the pw
// command (the session's token; the page itself only reads) and the API call it makes.
type Control struct {
	Name string `json:"name"` // fire | pause | resume
	Cmd  string `json:"cmd"`
	Path string `json:"path"` // POST
}

// DefControl is fire, pause or resume of a watch's or a job's schedule; the command names it by its
// id (watch-3), or by its name when it has none.
func DefControl(verb, id, kind, name string) Control {
	return Control{verb, "pw " + verb + " " + cmp.Or(id, name), "/v1/defs/" + kind + "/" + url.PathEscape(name) + "/" + verb}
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

// WatchRun is one run of a watch, from its record of kind watch (pw show <watch>): Output and Error
// are what the script printed, masked, as data.
type WatchRun struct {
	ID       string    `json:"id"`  // record-812
	Run      string    `json:"run"` // its workflow id
	Kind     string    `json:"kind"`
	At       time.Time `json:"at"`
	Version  int       `json:"version"`
	Outcome  string    `json:"outcome"` // ok | failed | waiting
	Findings int       `json:"findings"`
	Opened   int       `json:"opened"`
	Resolved int       `json:"resolved"`
	Error    string    `json:"error,omitempty"`
	Output   string    `json:"output,omitempty"`
}
