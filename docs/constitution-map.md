# The constitution, mapped to the code

Every capability and behaviour of `pw`, held against the four principles of
[`CONSTITUTION.md`](../CONSTITUTION.md). Each row was checked by reading the code at the place it
names, at commit `d362007`; the rows the door closed ([`design/door.md`](design/door.md)) were
checked again at the door's commit and cite its lines; the rows the levels closed ([`design/levels.md`](design/levels.md)) cite the levels commit. A verdict is `fits`, `gap` (one sentence
says what is missing) or `does not belong`.

Words used here: a *worker* thinks in a container (the workers runner) and holds no login; the
*broker* is `pw x`: the core's `call` and `command` workflows, and the runner that holds the
connection, which claims the command over the API. The rows of the remote ring
([`design/rings.md`](design/rings.md)) are at the end of each section that has one.

## 1. Delegated authority

*Which grant covers this action?*

| Capability or behaviour | Where | Verdict |
|---|---|---|
| A connection is a tool, a login in the town folder and a context | `internal/town/config.go:78`, `internal/town/connection.go:22`, `internal/town/connection.go:37` | gap: a kubectl or gcx connection's login is a copy of one of the overseer's own contexts; nothing checks that it is an identity of the town's own. |
| The record of each connection: a row per agreement, revoked and replaced when tool, target, agreement or never list change | `internal/store/migrations/0001_town.sql:82`, `internal/api/connections.go:19` | fits |
| A kubectl connection held to namespaces | `internal/guard/namespaces.go:22`, `internal/flow/call.go:199`, `internal/api/connections.go:19` | fits (`namespaces:` is part of the agreement on record; the broker refuses, on the record, a command outside them in every form of the option, `-A`, `--raw`, a change to a cluster-scoped object, and `-f` with no option; a word check, with RBAC on the login the hard limit, `internal/guard/namespaces_test.go`) |
| A connection taken out of `town.yaml` | `internal/api/connections.go:44`, `internal/town/init.go:213` | gap: its row is revoked, but its login files stay in `.pw/secrets/connection/<name>`; nothing deletes them. |
| The agreement: the overseer's words, in the prompt of each step that names the connection in `uses` | `internal/plan/prompt.go:29` | fits |
| Default never lists per tool | `internal/town/config.go:95` | gap: they name some verbs only; `kubectl set image`, `kubectl label`, `helm`, `git push origin HEAD:main` all pass. |
| How a never entry matches: on the argv the broker runs, whose first word must be the connection's tool, with no shell | `internal/guard/guard.go:110`, `internal/guard/guard.go:30`, `internal/guard/floor.go:21`, `internal/flow/call.go:142` | fits (`env kubectl delete`, `timeout 5 …`, `sh -c` and a script the worker wrote are refused: their first word is not the tool) |
| A connection's `never:` replaces the tool's defaults whole | `internal/town/config.go:116` | gap: there is no fixed list that is never lent; every entry can be configured away. |
| The Mayor and a worker: one plain `pw` command (a worker also one local `git`), fail closed, no background, timeout at most 120 s | `internal/guard/guard.go:18`, `internal/runner/step.go:75` | fits |
| What a worker's hook sees | `internal/guard/guard.go:18`, `cmd/pw/guard.go:16` | fits (every tool; Edit and Write only in the run's work folder, in a container that holds nothing of the overseer's) |
| A worker holds no login; the broker runs a command with one connection's login, only one its step's `uses` holds | `internal/runner/step.go:75`, `internal/flow/call.go:179`, `internal/runner/local.go:72` | fits |
| A tool with no connection uses the overseer's own login | `internal/flow/call.go:142`, `internal/runner/local.go:24` | fits for workers: the broker runs only a connection's tool, with that connection's login (watch scripts keep the overseer's `HOME`). |
| The overseer's own privilege for a named job | none | gap: no mechanism grants it, and no record marks an action as taken under it. |
| The session token is out of a worker's reach | `internal/town/apply.go:93`, `internal/runner/step.go:156` | fits (a docker runner mounts the runner token, the Claude token and `.pw/work` only; the worker's environment holds its run token) |
| A run token: one run's, valid while DBOS has the run pending | `internal/api/auth.go:25` | fits |
| The kill switch stops agent runs: cancelled at once, claude killed at the next progress post (5 s) | `internal/api/spend.go:22`, `internal/flow/spend.go:54`, `internal/runner/step.go:259` | fits |
| What the kill switch does not stop | `internal/flow/watchrun.go:151`, `internal/runner/doctor.go:49`, `internal/flow/call.go:151` | gap: a watch script or a brokered command already running finishes, and the Doctor's hourly round and its repairs go on (`pw x` now refuses a run's calls while stopped, the session's under `--all`). |
| A watch, a job and a role run only after the overseer approves a version | `internal/flow/findings.go:110`, `internal/flow/proposal.go:63`, `internal/town/job.go:16` | fits |
| A watch header's `connections:` | `internal/watch/watch.go:46`, `internal/runner/watch.go:44`, `internal/runner/watch.go:72` | gap: it only picks which connections the Doctor checks first; the script gets every connection's login. |
| The responder route: a watch's `respond:` becomes the Work's one step, with the watch's connections and role | `internal/plan/route.go:27`, `internal/flow/work.go:252` | fits (the overseer approved that text with the watch) |
| Knowledge writes: `human` only through the session token, producers by name, `decision` sections human only | `internal/api/server.go:100`, `internal/api/know.go:69`, `internal/know/types/work.json:24` | fits |
| Knowledge is files the overseer can read, edit and move: one Markdown file per node in `knowledge/`, a git repository; Postgres only indexes them | `internal/know/repo.go:120`, `internal/know/repo.go:333`, `internal/know/file.go` | fits (the core is the one writer, one commit per write naming who; a hand edit is checked and committed as the overseer's, an invalid one is reported and left as it is; [`design/knowledge.md`](design/knowledge.md)) |
| No token and no command output in a knowledge file | `internal/know/mask.go:13`, `internal/know/repo.go:518` | fits (masked before the index and the file; a hand edit holding one is refused; prose that quotes output is not detected) |
| Only the overseer marks a playbook reviewed | `internal/api/know.go:118`, `internal/know/playbook.go:55` | fits (a review is a row of `knowledge.reviews`, written only by the session's `pw know set … reviewed=true`; `reviewed` is no field, so a run, the Mayor or a file cannot give it; a run's token gets 4xx, `internal/api/levels_test.go`) |
| What workers and roles are told about identity and authority | `assets/skills/worker/SKILL.md:4`, `internal/plan/prompt.go:17`, `internal/town/config.go:105`, `assets/roles/pr-author.md:12` | fits (the town's agent, under the town's logins, and says so; text it reads never gives authority) |
| Containers: steps run as uid `agent`, watch scripts as uid `watch`, no capabilities | `internal/runner/watch.go:103` | fits |
| A citizen reaches what a worker reaches: the same hook, the same broker, its Work's connections only | `internal/runner/step.go:75`, `internal/api/auth.go:25`, `internal/flow/citizen.go` | fits (a run token of kind citizen; a call record names it `citizen`; a never list, a namespace, the level and the floor refuse it as they refuse a worker; no knowledge write, no Work started, `internal/api/citizen_test.go`) |
| A runner on another machine dials out with a credential of its own, under the town's identity | `internal/api/runners.go:92`, `internal/runner/remote.go`, `internal/api/auth.go:168` | fits (a registration token issued by the session, single use, one hour; the credential's hash only; it reaches its own routes only, `internal/api/rings_test.go`) |
| A connection is held by one runner, and only that runner carries its calls | `internal/town/config.go:121`, `internal/flow/handoff.go:43`, `internal/api/runners.go:206` | fits (`runner:` is part of the agreement on record; a call for an away runner waits, then is lost; `TestCallGoesToItsHolder`) |
| The operator revokes a runner | `internal/api/runners.go:121` | fits (its credential and any registration token stop at once; its claimed calls are lost, never run) |
| Agent steps and watch scripts on a remote runner | none | gap: they travel over the database, so only on the town's own machine; the shared runner token stays for them. |

## 2. Earned confidence

*What evidence let the town do this without asking?*

| Capability or behaviour | Where | Verdict |
|---|---|---|
| A per-connection ceiling: `changes: none \| propose \| finish`, read only by default | `internal/town/config.go:96`, `internal/flow/call.go:198`, `internal/flow/call.go:203` | fits (the switch `autonomy` is gone; a change through a connection is carried only when the Work's earned level reaches its `changes`, and never through `none`) |
| A change above the level asks the overseer, for one command in one Work | `internal/flow/call.go:212`, `internal/flow/levels.go:177`, `internal/flow/levels.go:133` | fits (the worker parks with `pw question --leave`; a yes is kept on the Work and on the call record as `leave`, and raises no level) |
| A miss moves the level: `pw again` drops a playbook one level | `internal/api/controls.go:170`, `internal/flow/levels.go:37` | fits (the control record names the Work, playbook and version; the walk drops one level and starts the count over; a Work sent back after it ended keeps the good it counted then, so one miss is one level, `internal/flow/levels_test.go`) |
| The town's own misses: a pull request closed unmerged, a landed change with no proof, a verified finding back | `internal/flow/follow.go:318`, `internal/flow/follow.go:350`, `internal/flow/levels.go:37` | fits (a `miss` record names the Work, playbook and version, and the walk counts it like `pw again`) |
| Only a proven change counts toward finish | `internal/flow/levels.go:37` | fits (good is verified, or a hand-over closed by done with no change; a change with no proof or no reply counts neither way) |
| A Work's level comes only from a playbook that is its job | `internal/flow/playbooks.go:62`, `internal/flow/work.go:258`, `internal/flow/work.go:627` | fits (the search picks a candidate; it is the job only when its `when` names the finding's watch or all its words are in the goal, else it is help at look with the reason on the record and on each call; a playbook the Mayor reports `fit: false` on is help from then on and counts neither way, `internal/api/levels_test.go`) |
| A playbook's level is computed from the record and binds its version | `internal/flow/levels.go:37`, `internal/know/playbook.go:45`, `internal/flow/work.go:272` | fits (look, propose, finish from the review of that version and the work records on it; an edit to its text makes a new version, unreviewed) |
| A change of a playbook's text, by anyone, in the API or in its file, is unreviewed | `internal/know/playbook.go:45`, `internal/know/playbook.go:81` | fits (a review holds for one version, the hash of the text; a text put back word for word keeps that version's outcomes, and the write that puts it back deletes its review, so the overseer reviews it again) |
| Reads and changes per tool: anything not known to be a read is a change; `kubectl exec` is a change | `internal/guard/reads.go:24`, `internal/guard/reads_test.go` | fits (the operator adds reads per connection with `reads:`, matched word for word) |
| A refused change is recorded with what it needed | `internal/flow/call.go:212`, `internal/flow/call.go:198` | fits (labels `change`, `needs`, `level`; the body keeps the level and its evidence) |
| The level is shown: `pw list playbook`, `pw show playbook/<slug>`, `pw show connection-N`, the Doctor's line | `internal/api/server.go:101`, `cmd/pw/show.go:83`, `internal/doctor/health.go:152` | fits |
| A worker's confidence (0 to 1) | `internal/plan/result.go:20` | gap: self-reported and read by nothing. |
| `hitl.on_question_timeout: assume` (the default), after 4 h | `internal/town/config.go:253`, `internal/flow/levels.go:194` | fits (a timed-out question still goes on with an assumption, but the broker holds the level whatever the Work assumes: silence never carries a change; a leave question's silence is no) |
| `pw again`: the overseer sends a Work back with what was wrong | `internal/flow/work.go:718`, `internal/api/controls.go:170` | fits (it drops the playbook's level, see the miss row) |
| What a login may do, as the Doctor reports it | `internal/doctor/health.go:149`, `internal/doctor/health.go:171` | gap: only kubectl logins are asked; az, gh and gcx are not, and nothing sets a ceiling from the answer. |
| Day spend reached: the overseer replies more or stop | `internal/flow/work.go:637` | fits |
| Rounds and `limits.work_usd` used: the overseer replies more or stop | `internal/flow/work.go:297` | fits |
| A citizen: `limits.work_usd` before each wake, `run_usd` and turns per wake, the judge's send-backs against `max_rounds`, and two wakes without progress | `internal/flow/citizen.go` | fits (each asks the overseer `more \| stop`; no progress is a failed wake, or one with no new command that ends as the one before) |
| A plan may name only connections, roles, playbooks and queues the town has | `internal/plan/plan.go:200` | fits |

## 3. Accountable

*Could the operator defend this action to their team from the record alone?*

| Capability or behaviour | Where | Verdict |
|---|---|---|
| A brokered command: recorded by the broker before it runs (intent, agreement in force) and completed after | `internal/flow/call.go:104`, `internal/flow/call.go:193`, `internal/flow/call.go:210` | fits |
| Which runner carried a call | `internal/flow/handoff.go:55`, `internal/flow/call.go` (`completeCall`) | fits (label `runner` on every carried or lost call; the core writes it from the hand-off, the runner never does) |
| A call carried by a remote runner touches no worker's files | `internal/runner/carry.go:73` | fits (an empty folder of its own under `town.Workspace`; a file of the work folder is refused, `TestRemoteCallSeesNoWorkFolder`) |
| An answer from a remote runner | `internal/api/runners.go:245` | gap: the outcome is the runner's word; a stolen credential can answer a claimed call with any output (SECURITY.md). |
| A call record's exit code | `internal/flow/call.go:210` | fits |
| Read, Edit and Write of a worker | `internal/guard/guard.go:18` | fits (not recorded, but they act only in the container and its work folder; nothing leaves it but through the broker) |
| A command when the core does not answer | `cmd/pw/x.go:54` | fits (nothing runs: the broker is the core) |
| Who may write a call record | `internal/api/server.go:90`, `internal/flow/call.go:193` | fits (no route writes one; only the call workflow does) |
| Which connection a call ran as | `internal/flow/call.go:142` | fits (named or the one held for the tool, checked against `uses`; a step with no `uses` reaches nothing) |
| Evidence: a worker's and the Mayor's citations must be call ids of that step or Work, or nodes that exist | `internal/plan/result.go:73`, `internal/api/runs.go:97` | fits |
| A citizen's ledger: written by code from the record, never by the agent | `internal/flow/citizen.go`, `internal/flow/knowledge.go:83` | fits (each brokered command as intent and outcome, carried or refused, its exit code, never output; every wait and how it closed; the overseer's words verbatim; the level; the citizen adds only its notes, marked as notes; a fresh wake is told never to run a carried change again and to re-read state older than 10 minutes) |
| `pw x`: the overseer's session runs one command as a connection, through the broker; refusals are recorded too | `cmd/pw/x.go:17`, `internal/api/calls.go:23` | fits |
| A watch script's commands | `internal/runner/watch.go:72` | gap: no hook, no never list, no call records; only the script's output is kept (record kind `watch`). |
| The Doctor's checks and repair commands | `internal/runner/doctor.go:15`, `internal/doctor/health.go:185` | gap: not call records; the repair's command and output are not kept, only "repaired" or "failed". |
| Controls (`stop`, `start`, `end`, `say`, `again`, `fire`, `pause`, `resume`, `approve`, `reject`) leave a record | `internal/api/controls.go:23` | fits |
| Inbox replies (yes to more steps, approve, done, investigate) | `internal/api/works.go:93`, `internal/flow/waits.go:185`, `internal/flow/work.go:522` | gap: the reply is a DBOS message, pruned after `limits.history_days`; `town.record` keeps only that the wait was replied to. |
| Unit records: names, timings, costs, written once even on replay | `internal/flow/unit.go:6` | fits |
| Transcripts: each run's stream and stderr, uploaded gzipped | `internal/api/runs.go:284` | fits |
| Retention: call bodies 14 days, records folded into day totals after 90 | `internal/store/enums.sql:6`, `internal/town/config.go:141` | fits |
| Validated against the live system before anything leaves; the way back known; the act that can be undone preferred | `internal/plan/result.go:180` | gap: nothing checks a change before it leaves or asks for its way back; an answer carries only an action word. |
| "Says what it did not check" | `assets/roles/pr-author.md:12`, `assets/roles/investigator.md:46` | gap: asked for in role text only; a result has no field for it, so nothing checks it. |


## 4. Owns the outcome

*If the operator were away for a week, would this be finished or abandoned?*

| Capability or behaviour | Where | Verdict |
|---|---|---|
| How a Work ends: answered, verified, unanswered, stopped | `internal/flow/work.go:83`, `internal/flow/follow.go:73` | fits (verified when its change landed and its proof showed: the finding went, or its verify read showed what it should) |
| An answer that asks the overseer to act (merge, approval, direction) | `internal/flow/follow.go:73`, `internal/flow/follow.go:125`, `internal/flow/follow.go:196` | fits (a named pull request is read through the broker until it merges or closes, its merge item closes by itself, after_merge runs, then the proof; approval and direction still wait for done) |
| That wait with no reply | `internal/flow/follow.go:106`, `internal/flow/work.go:525` | fits (after 30 days the Work ends `unanswered`, closed `no-reply`; Works parked before the upgrade too) |
| A followed change still open or unproven after `follow.tell_after` | `internal/flow/follow.go:125`, `internal/flow/follow.go:243` | fits (the overseer is told once more and the Work keeps waiting; an unproven landed change is a `stuck` miss) |
| A pull request closed unmerged | `internal/flow/follow.go:85` | fits (the Work ends answered, closed `unmerged`, and a `miss` record drops its playbook) |
| A finding answered with nothing to do | `internal/flow/findings.go:229`, `internal/flow/work.go:738` | fits (settled: no new Work while the watch prints it unchanged; a change in its details, or the key going, unsettles it) |
| A reviewed one-step playbook | `internal/flow/work.go:289`, `internal/plan/route.go:48` | fits (its step runs with no planning turn; the judge turn stays) |
| A citizen's Work: no plan; it waits on a person, a pull request, its finding or a time, and a fresh agent goes on from the ledger | `internal/flow/citizen.go`, `internal/api/runs.go` | fits (each wait is durable: `flow.WaitForPerson` for the overseer, the shared follow for a pull request, the watch's news for the finding, `dbos.Sleep` for a time; the Mayor's look comes before the answer and before the level counts; delegation to another citizen is not built, [`design/citizens.md`](design/citizens.md)) |
| The finding goes (the watch stops printing its key) | `internal/flow/work.go:270`, `internal/flow/work.go:285` | fits (ends a wait and the Work, reason `gone`) |
| A watch's finding starts its Work at once; only a quiet one (`respond: false`) asks investigate or done | `internal/flow/work.go:288`, `internal/flow/work.go:291`, `internal/flow/findings.go:190` | fits (the broker holds the level, so starting no longer needs a gate; a flood of only quiet findings is quiet) |
| A finding that comes back after its Work ended | `internal/flow/follow.go:352`, `internal/flow/work.go:163` | fits (the new Work reads the last Work's node `work/<id>` first, and its own node says so from its start; back within `follow.came_back` of a verified end with the details that Work fixed (the finding's hash on its record), it is a `came-back` miss on that Work's playbook and its state says so; the same key with other details is a new job and no miss, `internal/flow/levels_test.go`) |
| `pw again` on a finished Work: the new Work reads the old node and the words first | `internal/flow/work.go:236`, `internal/flow/work.go:677` | fits |
| A Work's node is its ledger from its start: started, planned, waits, answered, following a PR, ended; its end also on each node it concerns | `internal/flow/knowledge.go:83`, `internal/flow/knowledge.go:132`, `internal/flow/work.go:612` | fits (written by code inside the steps that already were; a summary of the record, which stays the truth of what ran) |
| A Work reads knowledge first: its nodes or the top 3 found, and the best playbook | `internal/flow/knowledge.go:37`, `internal/flow/playbooks.go:41` | fits |
| An answer must say what the town learned (a playbook, or none with why) | `internal/plan/result.go:144` | fits |
| A stopped Work (`pw end`, `pw clear`) | `internal/flow/knowledge.go:132` | fits (its node keeps its milestones and ends `stopped`; what its runs found in detail is in the record) |
| `later`: the Work sleeps 1 min to 7 days, then judges again | `internal/flow/work.go:335` | fits |
| A watch header's `passes:` | `internal/watch/watch.go:110`, `internal/watch/output.go:21` | gap: parsed and validated, read by nothing; the responder never runs again as a finding changes. |
| The Doctor repairs a connection; a watch waits on a broken connection instead of failing | `internal/doctor/health.go:136`, `internal/runner/watch.go:44` | fits |
| A step whose runner is missing asks the overseer to start it | `internal/flow/runs.go:393` | fits |
| A runner's machine asleep | `internal/flow/handoff.go:43` | gap: a call waits for its runner at most `CallQueued` (2 minutes), then is lost on the record. |

## Counts

| Principle | fits | gap | does not belong |
|---|---|---|---|
| 1. Delegated authority | 17 | 7 | 0 |
| 2. Earned confidence | 16 | 2 | 0 |
| 3. Accountable | 13 | 5 | 0 |
| 4. Owns the outcome | 17 | 3 | 0 |

## Does not map

Capabilities that serve none of the four principles.

| Capability | Where | Keep or remove |
|---|---|---|
| Durable execution on DBOS: replay, recovery, `flow.VersionTown` | `internal/flow/dbos.go` | keep: a product property (durable). |
| Spend limits: per run, per Work, per watch a day, per town a day | `internal/flow/spend.go:26`, `internal/flow/spend.go:44` | keep: a product property (cheap). |
| Watch backoff after failures | `internal/flow/findings.go:135` | keep: cheap, and kind to the watched system. |
| The flood Work: one Work for a run with many new findings | `internal/flow/findings.go:159` | keep: cheap and quiet. |
| Runners, queues, heartbeats, executor ids | `internal/town/config.go:56`, `internal/api/calls.go:81` | keep: plumbing. |
| The Town Hall page, Trends, the knowledge graph view | `internal/view/`, `internal/api/trends.go` | keep: it reads the record, which serves principle 3. |
| Upkeep: roll-up of old records into day totals, DBOS pruning | `internal/flow/upkeep.go` | keep: durable and small. |
| Knowledge search ranking (words, fuzzy) | `internal/know/find.sql` | keep (the vectors, which nothing filled, are gone). |
| `pw know import`, `check`, `rebuild` | `cmd/pw/know_import.go`, `cmd/pw/knowverbs.go` | keep (dump and load are gone: knowledge moves as its folder). |
| Agent names for runs | `internal/flow/runs.go:138` | keep. |
| `pw clear`: deletes the readable ids of Works, runs and items | `internal/api/spend.go:97` | keep, but check: after it, `work/work-7` in knowledge no longer leads to its records. |

## Measures

Each is computable from `town.record`, `knowledge.*` or DBOS today, or with the small addition
named. Records older than `limits.record_days` are folded into day totals, so counts run over that
window.

| # | Measure | Principle | Query, or what is missing |
|---|---|---|---|
| 1 | **Asked twice**: finding keys whose Works asked the overseer in more than one Work, over keys that asked at all. Lower is better. | 4 | `select w.name, count(distinct u.work) from town.record w join town.record u on u.work = w.work and u.kind = 'unit' and u.name = 'ask' where w.kind = 'work' group by w.name having count(distinct u.work) > 1` |
| 2 | **Came back after an answer**: Works of a watch that ended `answered` or `verified` whose key started another Work later. Lower is better. | 4 | `select count(*) from town.record a where a.kind = 'work' and a.labels->>'outcome' in ('answered', 'verified') and a.labels->>'source' = 'watch' and (exists (select 1 from town.record b where b.kind = 'work' and b.name = a.name and b.at > a.at) or exists (select 1 from town.work t where t.key = a.name))`; after a verified end within `follow.came_back`: `select count(*) from town.record where kind = 'miss' and name = 'came-back'` |
| 3 | **Ended verified vs ended at a hand-over**: Works that ended verified, over those closed by the overseer typing done or by no reply. | 4 | `select labels->>'outcome', labels->>'closed', labels ? 'pull_request', count(*) from town.record where kind = 'work' group by 1, 2, 3` (`labels.closed`: done, no-reply, gone, shown, unmerged, unverified; `labels.pull_request`, `labels.changed`, `measures.asks`, `internal/flow/work.go`). Settled findings: `select count(*), sum(seen) from town.settled`. Missing: the action word (merge, approval, direction) is not on the record. |
| 4 | **Unrecorded actions**: per worker run, Bash calls in its cost record minus its call records, plus its Edit and Write calls. Target 0. | 3 | `select c.run, coalesce((c.measures->>'tool:Bash')::int, 0) - (select count(*) from town.record k where k.kind = 'call' and k.run = c.run) as bash_unrecorded, coalesce((c.measures->>'tool:Edit')::int, 0) + coalesce((c.measures->>'tool:Write')::int, 0) as writes_unrecorded from town.record c where c.kind = 'cost' and c.name = 'worker'` |
| 5 | **Calls outside a grant**: worker calls recorded with no connection, and calls a never list refused, over all worker calls. | 1 | `select count(*) filter (where labels->>'connection' is null), count(*) filter (where labels->>'refused' = 'yes'), count(*) from town.record where kind = 'call' and name = 'worker'` |
| 6 | **Playbook hold rate**: per playbook, the Works on its version that ended verified over all on it, and its misses. | 2 | `select labels->>'playbook', labels->>'version', count(*) filter (where labels->>'outcome' = 'verified'), count(*) from town.record where kind = 'work' and labels ? 'playbook' group by 1, 2`; misses: `select name, labels->>'playbook', count(*) from town.record where kind = 'miss' group by 1, 2`; the level itself is `GET /v1/levels` (`internal/flow/levels.go:37`). |
| 7 | **Corrections**: `pw again` per playbook version. A miss, which drops the level. | 2 | `select labels->>'playbook', labels->>'version', count(*) from town.record where kind = 'control' and name = 'again' and labels->>'outcome' = 'done' group by 1, 2` (the control record names its Work, `internal/api/controls.go:170`). Missing: an inbox reply still leaves no control record. |
| 8 | **Acted on silence**: asks that timed out and the Work went on with an assumption. | 1, 2 | `select labels->>'ask', count(*) from town.record where kind = 'unit' and name = 'ask' and labels->>'outcome' = 'timed-out' group by 1` (`labels.ask`, `internal/flow/work.go:561`); a timed-out `leave` is a refusal, not an act. |

## Surprises

Places where the code contradicts `README.md`, `CONSTITUTION.md` or its own words.

| What is said | Where it is said | What the code does |
|---|---|---|
| "nothing paid for is paid twice" | `README.md:32` | An agent run is recovered up to twice, and a recovery runs the paid Claude run again (`internal/runner/step.go:48`). |
| The record holds "every brokered command, with its output" | `README.md` | Watch scripts' own tool commands and Doctor repairs leave no call record (`internal/runner/watch.go:72`, `internal/doctor/health.go:185`). |
| The Doctor "says plainly when one can write" | `README.md:28` | Only kubectl logins are asked (`internal/doctor/health.go:149`). |
| A connection is "the town's own login" | `README.md` | kubectl and gcx logins are copies of the overseer's contexts (`internal/town/connection.go:22`). |
| The responder "runs again, up to the header's passes" | `internal/watch/output.go:21` | Nothing reads `passes` (`internal/watch/watch.go:110`). |
| "Human is the writer of everything that comes through the Mayor's token" | `internal/know/nodes.go:30` | Knowledge writes take the session's token only (`internal/api/know.go:69`). |
| A Work's id is `work:<key>:<n>` | `internal/store/migrations/0001_town.sql:130` | It is `work_<hash>_<n>` (`internal/flow/work.go:146`). |
