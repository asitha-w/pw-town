# One path for all work

Every piece of work enters the town the same way, runs on seven workflows with generic names, and
leaves the same record behind. What the town does stays the Mayor's decision; what the engine does
becomes the same for every trigger.

```
schedule ─► probe ─► script          a script looks
    │          │
    │          ▼
    └──────► intake ◄── a person (pw ask), an alert, the Mayor's "look again later"
                │
                ▼
              work ─► agent          the Mayor's flow; agents do the legwork
```

An agent never runs outside `work`. Nothing reaches `work` except through `intake`.

## The seven workflows

| Name | Runs on | What it does | Was |
|---|---|---|---|
| `schedule` | core | Fires on a cron, or once at a set time. Its target is a probe, or a job for an agent. | `watchTick` |
| `probe` | core | One check: sends a script to a runner, waits, passes the output to `intake`. | `watchStart` |
| `script` | runner | Runs a script on the host and returns its raw output. | `watchRun` |
| `intake` | core | The one front door. Takes a signal (findings, a question, an alert, a scheduled job, a follow-up), opens, feeds or closes the Thread, and starts `work` when work is due. | `applyWatch`, and the start logic in the API |
| `work` | core | The Mayor's flow on a Thread: plan, run agents, judge, answer, learn. The only workflow whose steps are decided at run time, from the playbook and the Mayor's plan. | `investigation` |
| `agent` | runner | One Claude run with a role, connections and limits. Workers and Mayor turns both use it. | `step` |
| `upkeep` | core | Daily housekeeping of DBOS history and of the town's own records. | `retention` |

These are the engine's names, in `flow/names.go` and nowhere else. The town's words for what a
person works with (watch, Thread, investigation, playbook, Mayor) do not change in this plan.

**Decided:** the workflow is `work`; one step's id, which the product called the work id, is a task id (`town.tasks`, `task:<id>`).

## What stays in the engine, whoever wrote the plan

The spend gates, the kill switch, the rounds cap, the step deadline and each connection's agreement
and never list are checked by the engine before work starts. No plan, playbook or schedule can
leave them out. A step may narrow what it uses; nothing in this plan widens what a connection may do.

## Units

A unit is one named piece of a workflow's work with an input, an output and one way of being run:
`route`, `playbook`, `judge` (a Mayor turn), `rounds` (run the plan's ready steps, judge, repeat),
`agent`, `ask` (wait for a person), `know` (load or write knowledge), `answer`, `learn`, `threads`
(turn findings into Threads), `signal` (any other signal's transaction), `record` (a run's history).

Units are Go functions and they stay big. A new order of existing units is a small new workflow; new
logic is a new unit. There is no flow language and no interpreter: the plan language stays the one
place where steps are data.

Every unit runs through one wrapper. The wrapper is where the engine's gates are checked, where the
unit's DBOS step name and attributes are set, and where its telemetry record is written. Steps 3 and
4 read only what the wrapper leaves behind.

## Telemetry: one stable table

`town.telemetry` is the town measuring itself. Few hard columns, the rest as documents, so new
measures need no schema change:

| Column | What |
|---|---|
| `id` | identity |
| `at` | when the thing ended |
| `kind` | what sort of record: `unit` from step 1; later kinds are added as rows, not columns |
| `name` | which unit, workflow or schedule |
| `thread_id` | the Thread it belongs to, when it has one |
| `run` | the DBOS workflow id it happened in |
| `labels` | jsonb of words to group by: workflow, role, model, queue, runner, outcome, reason, watch, playbook |
| `measures` | jsonb of numbers to add up: waited_ms, ran_ms, cost_usd, tokens_in, tokens_out, attempt, round |

Rules of the table:

- One record per unit run, written once: a replay after a crash writes nothing twice.
- Names, timings and costs only. Never a prompt, an answer, a finding or a secret.
- The core writes it. A runner has no rights on the town's tables and gets none.
- The run trace, the trends and any later export read these records and DBOS; none keeps a second
  story of what happened.
- `upkeep` keeps raw records `limits.telemetry_days` (90) and leaves daily totals behind as records
  of kind `day`.

## Steps, one at a time

Each step is built on its own branch, passes `make check`, is verified, is merged to `main`, and is
running on a live town before the next one starts. Each leaves behind what the next one reads, so
nothing is built twice.

- [x] **1. Names, units, the record.** No behaviour change.
  - The seven names replace the old ones; nothing answers to an old name.
  - `investigation` and `applyWatch` are cut into units behind the one wrapper. The order of work,
    the DBOS step names a replay depends on within a run, the plan language and every prompt stay
    as they are.
  - Every workflow carries `kind` and, when it has one, `thread` as DBOS attributes: `schedule`,
    `probe`, `script` and `intake` as `work` and `agent` do today.
  - `town.telemetry` exists and the wrapper writes it.
  - Proof: `TestInvestigation` and `TestRunnerDiesMidStep` pass with no change to what they
    assert; a new test shows a run that is killed and replayed leaves exactly one record per unit;
    a watch tick end to end leaves the records of its chain.
- [x] **2. One front door.**
  - `intake` is the only way work starts: `pw ask`, `pw thread reinvestigate`, an alert, a job's
    schedule, a probe's findings and the Mayor's later look all hand it a signal. One Thread, one
    running `work`, stays the database's rule. The alert signal has no caller yet: a way in from
    outside is new reach and the owner's decision.
  - A schedule's target is a probe or a job, started as a child; each fire leaves a `fire` record
    (target, name, how late it fired). A job is a goal and a role with no script, run every 1h to
    24h. It has no trial; it waits for the overseer's approval as a new watch does, and each run
    goes through `intake` onto the job's Thread, where its result goes to a Mayor turn.
  - The Mayor's judge turn may ask for a later look, waiting 1m to 7d. The investigation ends
    unanswered (reason `later`); after the wait `intake` starts a new investigation on the same
    Thread that follows the first. Its steps may use only the connections the first one's steps
    used, its rounds and spend count against the first one's limits, and it drops itself if other
    work is running on the Thread when it fires.
  - An agent's result goes to a Mayor turn; a plan closes without one only by the Mayor's own
    `done:` rule, and a cheaper close for a responder is left until the trends show what those turns cost.
  - Proof: each kind of signal reaches `work` through `intake` and no other way (a test fails if
    `work` is started from anywhere else); a later look survives a core restart and fires once.
- [x] **3. See it and steer it.** Read-only first, then controls.
  - The run trace on the Thread page: the tree of workflows for the Thread and the recorded steps
    inside each, with status, duration, cost and what it waits on. A Thread older than DBOS's history
    falls back to the town's record without engine timing.
  - The trace shows a pending later look with the time it fires.
  - The Town State tab in the Town Hall: the seven workflows (queued, running, waiting on a person,
    failed in the last day), queues, schedules with last and next fire, recent failures linking to
    their trace.
  - The controls are `pw` commands: `pw work stop <inv>` (a running investigation ends stopped,
    its workflow cancelled with its children; on an ended one, the later look it waits on is
    cancelled), `pw thread reinvestigate <thread>`, `pw watch fire|pause|resume <name>` and
    `pw job fire|pause|resume <name>`. The trace and Town State rows show the command that applies to
    a row in its state; the page has no buttons and only reads. Each control leaves a
    town.telemetry record of kind `control`.
  - Rewind from a chosen step was not built: DBOS 1.8.0 cannot keep the town's record consistent
    for it (the town's writes after the step are applied again, and finished agents are reused,
    not rerun). What exists is reviving a failed run from its failed step: `pw thread reinvestigate`
    on a failed investigation runs it again from the step that failed, and every step it recorded
    before stands.
  - Proof: the trace of a finished and of a running Thread matches DBOS and the town's tables; each
    command is shown only where it applies, and a failed run revived reruns its failed step and
    nothing before it.
- [x] **4. Trends.**
  - A Trends tab over `town.telemetry`, by day and week: cost per answered Thread and by role, model
    and watch; time from signal to answer, queue wait, agent run time; asks per Thread and time
    parked on a person; Mayor turns and rounds per answer; findings per probe and the share closed
    by rule; first-round answers with and without a playbook; failures, deadlines and retries by
    role, connection and runner; late or missed schedule fires.
  - Built as 23 figures, by day for the last 14 days and by week for the last 12 (UTC), each with
    the one SQL statement that gives it under it.
  - Not shown, as the tab lists them, with why and the record each would need:
    - Time from signal to answer: no record holds it; a day's totals keep no Thread, so pairing
      intake's record with the answer's would change at a roll-up. Needs a measure on the answer
      record: the time since the signal that started the work.
    - Refused plans: a plan the checks refuse leaves the judge record's outcome at plan. Needs an
      outcome (refused) on the judge record, or a unit for the plan check.
    - Failures, deadlines and retries by connection: no record names the connection a step used
      (the later record counts them only). Needs a connection label on the agent record.
    - Missed schedule fires: a fire leaves a record only when it fires. Needs the schedule's cron
      and when it was active (approved, paused, resumed, the town stopped) as records.
    - Threads opened by an alert, the overseer, the Mayor or the Doctor: an alert's intake record
      does not say whether it opened the Thread or fed it; the others open Threads outside a unit.
      Needs a label on intake's record and a record when a Thread opens.
    - Asks per Thread: shown per investigation ended, as a count of distinct Threads does not survive
      a day's totals. Needs nothing more if per investigation will do.
    - Workflow errors by role and runner: failures by role and by runner count agent outcomes,
      not workflow errors; DBOS and the Town State tab hold those. Needs a record when a workflow
      ends in an error.
  - `upkeep` rolls records older than `limits.telemetry_days` into daily totals (kind `day`); the
    figures read raw and day records the same way, so they do not change at a roll-up.
  - Town State and Trends are read when their tab is shown, not with the whole page.
  - Proof: each figure on the tab equals a query a reader can run on the table.

Left out on purpose: an export to an outside collector. The table is the foundation; an export is a
second reader of it when someone needs one.

## Why this order has no rework

- Step 1 fixes the names, the attributes, the wrapper and the record. Everything later reads them.
- Step 2 adds paths, not machinery: each new path runs through the same wrapper, so it appears in
  the trace and the trends without either knowing about it.
- Step 3 only reads (DBOS and the town's tables); its controls are `pw` commands the page shows
  and never runs.
- Step 4 reads a table that has been filling since step 1, so the tab opens with history.

## Moving a live town

DBOS finds a workflow by its name, so the rename needs a town with nothing unfinished.

1. Kill switch on; every open investigation ends or is stopped; no run is left pending or queued.
2. A one-off script outside this repository copies every table the step changes into a
   `town_keep_<step>` schema in the same database, then applies the step's schema change in place.
3. Build the binary and the image from `main`; `pw down`, `pw up`. At start the core re-applies
   every schedule under the new names.
4. `pw doctor`; one read-only watch resumed and followed end to end; then the rest, one at a time.
5. The `town_keep_<step>` schema is dropped once the next step is running.

## What each step is checked against before the next starts

- `make check` passes on the branch and again on `main` after the merge.
- The diff does what its step says and nothing from a later step.
- The step's proof tests exist and fail when the thing they prove is broken.
- On the live town: `pw doctor` is clean, a watch tick runs end to end, its telemetry records are
  there, and the row counts of the kept tables match the live ones.
