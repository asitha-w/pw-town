package flow

// Every name shared between the core and its runners lives here and nowhere else.

// The town is one DBOS application: the core and its runners.
const (
	AppTown = "town"

	// The version is fixed. DBOS recovers and dequeues only workflows of the version it runs, and a
	// town has one core, so raising it would strand every unfinished run. A workflow whose steps
	// change shape takes the new path behind dbos.Patch, so a run recorded before the change
	// replays the old one. The core cancels what an older version left at start (api.sweepStale).
	VersionTown = "town-8"
)

// Queues. Every core workflow, children included, runs on QueueCore: DBOS recovers a workflow
// started without a queue onto its internal queue, which every executor of the app takes from,
// runners too, and a runner has no core workflows registered (found by TestApplyRecovery).
const (
	QueueCore    = "core"
	QueueAgents  = "agents"
	QueueStaff   = "agents:staff"
	QueueWatches = "watches"
	AgentsPrefix = "agents:"
)

// Workflows: DBOS's eight workflow names, the same whoever or whatever started the work. The town's
// own words (watch, Thread, investigation, playbook, Mayor) are what a person works with; these are
// what DBOS records and lists. Each is used through its constant only, never spelled out.
const (
	WfSchedule = "schedule" // fires on a cron: starts its target, a watch's probe or a job's intake
	WfProbe    = "probe"    // one check, started by its schedule, by hand or as a trial: a script on a runner, its output to intake
	WfScript   = "script"   // on a runner: runs a watch script and returns its raw output
	WfIntake   = "intake"   // the one front door: takes a signal, opens, feeds and closes Threads, starts work
	WfWork     = "work"     // the Mayor's flow on a Thread: plan, agents, judge, answer, learn
	WfAgent    = "agent"    // on a runner: one Claude run, a worker step or a Mayor turn
	WfUpkeep   = "upkeep"   // daily housekeeping of DBOS's history
	WfTheme    = "theme"    // files open threads under themes: one small-model agent run
)

// ScheduleUpkeep is the daily schedule that starts upkeep.
const ScheduleUpkeep = "town:upkeep"

// Units: the named pieces of a workflow's work, each run through the one wrapper (run.unit), which
// writes one town.record of kind RecordUnit for each.
const (
	UnitRoute    = "route"    // read the Thread and route it
	UnitPlaybook = "playbook" // find the playbook the Mayor plans from
	UnitJudge    = "judge"    // one Mayor turn: the plan, or a verdict on a round
	UnitRounds   = "rounds"   // run the plan's ready steps together and wait for them
	UnitAgent    = "agent"    // wait for one agent workflow and record its end
	UnitAsk      = "ask"      // wait for a person
	UnitKnow     = "know"     // load or write Town knowledge
	UnitAnswer   = "answer"   // close the investigation: answered, unanswered or stopped
	UnitLearn    = "learn"    // what the Mayor learned, into its playbook
	UnitThreads  = "threads"  // turn a script's output into Threads, with the run's history
	UnitSignal   = "signal"   // any other signal's transaction: open, feed or close its Thread, and its work
	UnitRecord   = "record"   // a run's history: a plan's next version
	UnitScript   = "script"   // send a script to a runner, wait for it and record its end
	UnitPrune    = "prune"    // delete DBOS's record of old finished work
	UnitLater    = "later"    // start the Mayor's later look: intake, delayed, back on the same Thread
	UnitFire     = "fire"     // a schedule fires: start its target (probe or job) and record how late it was
	UnitRollUp   = "rollup"   // clear old bodies of town.record and leave old records as their day's totals
	UnitSettle   = "settle"   // let go of finished Threads: a closing line in Town knowledge, then the rows
	UnitTheme    = "theme"    // one theme agent run and what it filed
)

// The kinds of town.record, as 0001_town.sql says them (each a value of the set record in town.enums).
const (
	RecordUnit, RecordControl, RecordCall, RecordCost = "unit", "control", "call", "cost"
	RecordCheck, RecordHealth, RecordWatch, RecordDay = "check", "health", "watch", "day"
)

// Stopped is the SQL that says the kill switch is on (pw stop): the setting stopped exists.
const Stopped = `exists (select 1 from town.defs where kind = 'setting' and name = 'stopped')`

// Spent is the SQL for the dollars of the cost records that match where (an SQL condition).
func Spent(where string) string {
	return `coalesce((select sum((measures->>'cost_usd')::float8) from town.record where kind = '` + RecordCost + `' and ` + where + `), 0)::float8`
}

// Today is the SQL condition on a record of today (UTC), as the spend limits count it.
const Today = `at >= date_trunc('day', now(), 'UTC')`

// Messages (DBOS calls the channel of Send/Recv a "topic"; it is not a town Thread).
const (
	MsgPlan    = "plan"
	MsgAnswer  = "answer"
	MsgRunner  = "runner"
	MsgOutcome = "outcome"
	MsgReply   = "reply:" // + the inbox id
)
