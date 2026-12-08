# Lean in on DBOS

DBOS owns execution. The town's own tables own the record.

- **DBOS** is the one source of truth for anything that is running: status, attempts, deadlines,
  queues and concurrency, cancellation, recovery, schedules and backoff, live progress.
- **`town.*`** keeps what people and the town need after a run is gone: Threads, investigations (goal,
  outcome, answer), plans, the inbox, tool calls, usage, knowledge, connections, definitions, health.
- DBOS has no automatic cleanup, so the town prunes its history. Anything a person may need later
  is written into `town.*` when the run ends, never read only from DBOS.

## Who owns what after the change

| Table | Change |
|---|---|
| `town.tasks` | Stays: the grant behind a worker's token and the durable record of each step. Liveness, the runner and cancellation come from DBOS. |
| `town.watch_state` | Loses `last_tick_at`: DBOS starts each tick once. Keeps the last outcome and the backoff (`failures`, `delay_s`), the town's own rule. |
| `town.watch_runs` | Kept: the record of each run, written at its end. |
| `town.investigations` | Kept. One running per Thread stays the partial unique index, written in the same transaction as the row. A failed one is resumed by DBOS, not restarted. |
| `town.runners` | Kept for the heartbeat, unless DBOS gives an executor's liveness. |
| reads of `dbos.*` in SQL | Replaced by `ListWorkflows`, `GetWorkflowAggregates`, `ListQueues`. |

## Pull requests, one at a time

Each passes `make check` and is pushed before the next starts. The town stays stopped; dev2 only
for a read-only check; the `gh-new` watch, read-only, is the test watch.

- [x] **1. No stranded runs.** `VersionTown` is frozen; workflows change through `dbos.Patch`. At
  start the core lists unfinished workflows of any other version and cancels them, releasing their
  Thread, so none waits forever. (S)
- [x] **2. A step has a deadline.** `WithEnqueueTimeout` on every step enqueue: a dead runner fails
  the step instead of hanging the investigation. (S)
- [x] **3. Read through DBOS.** Each step workflow carries kind, thread, investigation, step, name and
  profile as DBOS attributes. The Town Hall, `pw work log` and the debug checks read through the
  DBOS client, not SQL on its tables. (M)
- [x] **4. Liveness and cancellation from DBOS.** Cancelling an investigation is one
  `CancelWorkflows` with `WithCancelChildren`; its steps go with it. Which runner runs a step comes
  from DBOS (the executor), and the task row's `runner` column, which nothing wrote, is gone. The
  runner keeps its kill poll: DBOS does not interrupt a running step. (M)
  *Changed from the first plan:* `town.tasks` keeps its name and stays. It is two things DBOS cannot
  be: the grant behind a worker's token (hash, scope, expiry), and the durable record of each step
  (result, fail reason, questions, parked or done), which must outlive DBOS's 14-day history.
  Renaming it would also rename "task" across the CLI and the short ids.
- [x] **5. A failed investigation resumes.** Asking again on a Thread whose investigation failed
  resumes it from its record (`ResumeWorkflow` onto the core queue); one that was cancelled ends and
  a new one starts. The last SQL on DBOS's tables is gone. (S)
  *Changed from the first plan:* one investigation per Thread stays the partial unique index. It is
  written in the same transaction as the investigation's row, so it is stronger than DBOS queue
  deduplication, and both would be the same rule kept twice.
- [x] **6. Watch ticks through DBOS.** A watch's schedule is a wall-clock cron on a UTC grid, so
  every process fires the same tick and DBOS starts it once (a tick's id is its schedule and time);
  the `last_tick_at` claim is gone. An `every:` off the grid takes the nearest point. (S)
  *Changed from the first plan:* backoff stays the town's own rule (skip ticks after three
  failures). DBOS has no backoff to replace it with; a delayed re-enqueue would add machinery, not
  remove a copy.
- [x] **7. Retention.** A daily DBOS schedule (`town:retention`, 03:30 UTC) deletes finished
  top-level workflows older than `limits.history_days` (14), each with its children. The town's
  tables already hold what people need when work ends, so nothing is copied first. (S)
- [x] **8. Proof.** A runner that dies mid-step reruns only that step and the Mayor's plan is
  not asked for again (TestRunnerDiesMidStep); a core that dies mid-investigation answers with no
  step run twice (TestInvestigation). The Documentation's Town architecture section has Durable
  work: what DBOS gives and what running it costs. (M)

## Moving a live town

Smaller than first planned: migrations are applied by name, and the new build reads and writes the
old schema as it is. The two columns it no longer uses (`town.tasks.runner`,
`town.watch_state.last_tick_at`) are left behind until a one-off script drops them.

1. Kill switch on; stop every open investigation (drained, not migrated).
2. Build the binary and the image; `pw down`, `pw up` so the core and the runners run the new build.
   At start the core re-applies every watch schedule on its UTC grid and adds `town:retention`.
3. A one-off script outside this repository backs the database up with `pg_dump`, drops the two
   columns, and checks they are gone.
4. `pw doctor`, then resume the watches one at a time.

## What running DBOS gives and costs

Gives: a restart never pays for a Mayor or worker call twice; a wait for a person survives any
restart; each step is dispatched once; queue limits and schedules live in one place.

Costs: Postgres is critical and its backups are the town's; workflow changes go through `Patch`,
never a version bump; history is pruned by the town; a DBOS upgrade is read and tried on a copy
first; the step running when its runner died runs once more.
