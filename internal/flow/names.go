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
// writes one town.telemetry record of kind TelemetryUnit for each.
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
	UnitRollUp   = "rollup"   // leave old town.telemetry records as their day's totals
	UnitSettle   = "settle"   // let go of finished Threads: a closing line in Town knowledge, then the rows
	UnitTheme    = "theme"    // one theme agent run and what it filed
)

// TelemetryUnit is the kind of a town.telemetry record that one unit run left.
const TelemetryUnit = "unit"

// TelemetryControl is the kind of the record a control from the overseer left (pw work stop, pw
// watch fire, ...): its name the control, its labels the target workflow and the outcome.
const TelemetryControl = "control"

// TelemetryCall is the kind of the record each recorded call leaves (POST /v1/calls/record): its
// name who asked (step, watch or session), its labels the connection, the tool (CallTool) and
// whether the never list refused it. No command text, no output.
const TelemetryCall = "call"

// CallTool is the SQL for a call's tool label from town.tool_calls.tool (the command's first word):
// one of the tools the town knows, else other. scripts/move-town-data.sh backfills with the same.
const CallTool = `case when tool in ('kubectl', 'az', 'gh', 'git', 'gcx') then tool else 'other' end`

// TelemetryDay is the kind of the record upkeep leaves for a day's records once they are old: per
// name and kept labels, the count (n) and the sums of the measures (TelemetryFacts).
const TelemetryDay = "day"

// Messages (DBOS calls the channel of Send/Recv a "topic"; it is not a town Thread).
const (
	MsgPlan    = "plan"
	MsgAnswer  = "answer"
	MsgRunner  = "runner"
	MsgOutcome = "outcome"
	MsgReply   = "reply:" // + the inbox id
)
