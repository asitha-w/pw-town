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

// Workflows.
const (
	WfInvestigation = "investigation"
	WfStep          = "step"
	WfWatchTick     = "watchTick"  // started by a watch's schedule
	WfRetention     = "retention"  // started daily by ScheduleRetention
	WfWatchStart    = "watchStart" // a trial, or a tick started by hand
	WfWatchRun      = "watchRun"
	WfApplyWatch    = "applyWatch"
)

// Messages (DBOS calls the channel of Send/Recv a "topic"; it is not a town Case).
const (
	MsgPlan    = "plan"
	MsgAnswer  = "answer"
	MsgRunner  = "runner"
	MsgOutcome = "outcome"
	MsgReply   = "reply:" // + the inbox id
)
