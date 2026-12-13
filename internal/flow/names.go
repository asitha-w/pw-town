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
	QueueCalls   = "calls" // brokered commands: served by the core, which hands each to the runner holding its connection
	AgentsPrefix = "agents:"
)

// Workflows: DBOS's names for the town's workflows, the same whoever or whatever started them.
// Each is used through its constant only, never spelled out.
const (
	WfSchedule = "schedule" // fires on a cron: starts its target, a watch's probe or a job's Work
	WfProbe    = "probe"    // one run of a watch: its script on a runner, then its findings into Works
	WfScript   = "script"   // on a runner: runs a watch script and returns its raw output
	WfWork     = "work"     // a Work from start to finish: knowledge, plan, runs, waits, what it learned
	WfCitizen  = "citizen"  // a Work run by one agent woken from its ledger (docs/design/citizens.md)
	WfAgent    = "agent"    // on a runner: one Claude run, a worker step or a Mayor turn
	WfCall     = "call"     // a brokered command: checked, recorded, carried by a runner, recorded again
	WfCommand  = "command"  // on the core: one brokered command handed to the runner that holds its connection
	WfProposal = "proposal" // a proposed watch or job waits for the overseer's approval
	WfUpkeep   = "upkeep"   // daily housekeeping of DBOS's history and of town.record
)

// ScheduleUpkeep is the daily schedule that starts upkeep.
const ScheduleUpkeep = "town:upkeep"

// Units: the named pieces of a workflow's work, each run through the one wrapper (run.unit), which
// writes one town.record of kind RecordUnit for each.
const (
	UnitJudge    = "judge"    // one Mayor turn: the plan, or a verdict on a round
	UnitRounds   = "rounds"   // run the plan's ready steps together and wait for them
	UnitAgent    = "agent"    // wait for one agent run and record its end
	UnitAsk      = "ask"      // wait for a person
	UnitKnow     = "know"     // load or write Town knowledge
	UnitAnswer   = "answer"   // the Work's end: answered, unanswered or stopped
	UnitLearn    = "learn"    // what the Mayor learned, into its playbook
	UnitFindings = "findings" // a watch run's output into Works and news, with the run's history
	UnitScript   = "script"   // send a script to a runner, wait for it and record its end
	UnitPrune    = "prune"    // delete DBOS's record of old finished work
	UnitFire     = "fire"     // a schedule fires: start its target (probe or job) and record how late it was
	UnitRollUp   = "rollup"   // clear old bodies of town.record and leave old records as their day's totals
)

// The kinds of town.record, as 0001_town.sql says them (each a value of the set record in town.enums).
const (
	RecordUnit, RecordControl, RecordCall, RecordCost = "unit", "control", "call", "cost"
	RecordCheck, RecordHealth, RecordWatch, RecordDay = "check", "health", "watch", "day"
	RecordWork, RecordMiss                            = "work", "miss"
)

// Stopped is the SQL that says the kill switch is on (pw stop): the setting stopped exists.
const Stopped = `exists (select 1 from town.defs where kind = 'setting' and name = 'stopped')`

// Spent is the SQL for the dollars of the cost records that match where (an SQL condition).
func Spent(where string) string {
	return `coalesce((select sum((measures->>'cost_usd')::float8) from town.record where kind = '` + RecordCost + `' and ` + where + `), 0)::float8`
}

// Today is the SQL condition on a record of today (UTC), as the spend limits count it.
const Today = `at >= date_trunc('day', now(), 'UTC')`
