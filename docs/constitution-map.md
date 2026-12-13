# The constitution, mapped to the code

Every capability and behaviour of `pw`, held against the four principles of
[`CONSTITUTION.md`](../CONSTITUTION.md). Each row was checked by reading the code at the place it
names, at commit `d362007`. A verdict is `fits`, `gap` (one sentence says what is missing) or
`does not belong`.

Words used here: a *host worker* is a worker step run by the local runner on the overseer's
machine; a *container worker* is one run by a runner in Docker.

## 1. Delegated authority

*Which grant covers this action?*

| Capability or behaviour | Where | Verdict |
|---|---|---|
| A connection is a tool, a login in the town folder and a context | `internal/town/config.go:78`, `internal/town/connection.go:22`, `internal/town/connection.go:37` | gap: a kubectl or gcx connection's login is a copy of one of the overseer's own contexts; nothing checks that it is an identity of the town's own. |
| The record of each connection: a row per agreement, revoked and replaced when tool, target, agreement or never list change | `internal/store/migrations/0001_town.sql:82`, `internal/api/connections.go:19` | fits |
| A connection taken out of `town.yaml` | `internal/api/connections.go:44`, `internal/town/init.go:213` | gap: its row is revoked, but its login files stay in `.pw/secrets/connection/<name>`; nothing deletes them. |
| The agreement: the overseer's words, in the prompt of each step that names the connection in `uses` | `internal/plan/prompt.go:29` | fits |
| Default never lists per tool | `internal/town/config.go:95` | gap: they name some verbs only; `kubectl set image`, `kubectl label`, `helm`, `git push origin HEAD:main` all pass. |
| How a never entry matches (`guard.Breaks`) | `internal/guard/guard.go:42`, `internal/guard/guard.go:83` | gap: the program must be the first word, so `env kubectl delete ...`, `timeout 5 kubectl delete ...`, `xargs` and a script the worker writes and then runs all pass. |
| A connection's `never:` replaces the tool's defaults whole | `internal/town/config.go:116` | gap: there is no fixed list that is never lent; every entry can be configured away. |
| The Mayor and a container worker: one plain `pw` command, fail closed, no background, timeout at most 120 s | `internal/guard/guard.go:137`, `internal/runner/step.go:76` | fits |
| What the hook of a host worker sees | `cmd/pw/guard.go:48`, `internal/runner/step.go:78` | gap: it checks Bash only; Read, Edit, Write, Glob and Grep run unchecked, anywhere on the machine. |
| Every connection's login is in every host worker's environment, whatever its step's `uses` | `internal/runner/step.go:100`, `internal/runner/step.go:128` | gap: `uses` chooses which agreements the worker reads, not which logins it holds. |
| A tool with no connection uses the overseer's own login | `internal/runner/local.go:48`, `internal/runner/step.go:128` | gap: the host worker gets the overseer's `HOME`; with no gh connection `gh` uses the overseer's own login, with no kubectl connection `KUBECONFIG` is empty and kubectl falls back to `~/.kube/config`, and ssh keys are the overseer's. |
| The overseer's own privilege for a named job | none | gap: no mechanism grants it, and no record marks an action as taken under it. |
| The session token is readable by a host worker | `internal/town/init.go:21`, `internal/town/init.go:33`, `cmd/pw/client.go:26`, `internal/api/server.go:70` | gap: it sits in `<town>/.pw/secrets/tokens/session`, readable by the overseer's user, which a host worker runs as (its `KUBECONFIG` names the town folder); with it a worker can reply in the inbox, approve and write knowledge as `human`. |
| A run token: one run's, valid while DBOS has the run pending | `internal/api/auth.go:25` | fits |
| The kill switch stops agent runs: cancelled at once, claude killed at the next progress post (5 s) | `internal/api/spend.go:22`, `internal/flow/spend.go:54`, `internal/runner/step.go:259` | fits |
| What the kill switch does not stop | `internal/flow/watchrun.go:151`, `internal/runner/doctor.go:49`, `internal/api/spend.go:29`, `cmd/pw/x.go:75` | gap: a watch script already running finishes, the Doctor's hourly round and its repairs go on, and `pw stop --all` is stored but `pw x` never reads it. |
| A watch, a job and a role run only after the overseer approves a version | `internal/flow/findings.go:110`, `internal/flow/proposal.go:63`, `internal/town/job.go:16` | fits |
| A watch header's `connections:` | `internal/watch/watch.go:46`, `internal/runner/watch.go:44`, `internal/runner/watch.go:72` | gap: it only picks which connections the Doctor checks first; the script gets every connection's login. |
| The responder route: a watch's `respond:` becomes the Work's one step, with the watch's connections and role | `internal/plan/route.go:27`, `internal/flow/work.go:252` | fits (the overseer approved that text with the watch) |
| Knowledge writes: `human` only through the session token, producers by name, `decision` sections human only | `internal/api/server.go:100`, `internal/api/know.go:69`, `internal/know/types/work.json:24` | fits |
| The playbook type lets the Mayor own `reviewed` | `internal/know/types/playbook.json:24`, `internal/know/playbook.go:132` | gap: only `Learn` setting it false keeps the Mayor from marking its own playbook reviewed; the type allows it. |
| What workers and roles are told about identity | `assets/skills/worker/SKILL.md:4`, `internal/town/config.go:104`, `assets/roles/pr-author.md:11`, `assets/roles/pr-babysitter.md:32`, `internal/plan/prompt.go:44` | does not belong: workers are told "to the outside world you are the overseer" and to make no mention of the town; the principle says the town acts under its own identity. The watermark is optional and empty by default (`internal/town/config.go:43`). |
| Containers: steps run as uid `agent`, watch scripts as uid `watch`, no capabilities | `internal/runner/watch.go:103` | fits |

## 2. Earned confidence

*What evidence let the town do this without asking?*

| Capability or behaviour | Where | Verdict |
|---|---|---|
| `autonomy: extension \| autonomous` | `internal/town/config.go:423`, `internal/flow/work.go:375` | gap: one switch for the whole town, set by hand, not per kind of job and not computed from the record. |
| What `extension` asks about | `internal/flow/work.go:274`, `internal/flow/work.go:375` | gap: it asks before a judge's extra round only; the Mayor's first plan and a responder step run without asking. |
| A playbook's `worked` report | `internal/know/playbook.go:153` | gap: it becomes a line of text in the playbook's log; a miss moves nothing. |
| The `reviewed` flag | `internal/plan/prompt.go:108`, `internal/know/playbook.go:39`, `internal/flow/playbooks.go:41` | gap: it is a note in the Mayor's prompt; an unreviewed playbook is picked and planned from exactly like a reviewed one. |
| `reviewed` set false on every change the Mayor makes | `internal/know/playbook.go:132`, `internal/know/playbook.go:140` | fits |
| A worker's confidence (0 to 1) | `internal/plan/result.go:20` | gap: self-reported and read by nothing. |
| `hitl.on_question_timeout: assume` (the default), after 4 h | `internal/town/config.go:224`, `internal/flow/work.go:361`, `internal/flow/runs.go:361` | gap: silence becomes leave to go on, with no evidence. |
| `pw again`: the overseer sends a Work back with what was wrong | `internal/flow/work.go:677` | fits (the correction path; it lowers no level, see `worked`) |
| What a login may do, as the Doctor reports it | `internal/doctor/health.go:149`, `internal/doctor/health.go:171` | gap: only kubectl logins are asked; az, gh and gcx are not, and nothing sets a ceiling from the answer. |
| Day spend reached: the overseer replies more or stop | `internal/flow/work.go:637` | fits |
| Rounds and `limits.work_usd` used: the overseer replies more or stop | `internal/flow/work.go:297` | fits |
| A plan may name only connections, roles, playbooks and queues the town has | `internal/plan/plan.go:200` | fits |

## 3. Accountable

*Could the operator defend this action to their team from the record alone?*

| Capability or behaviour | Where | Verdict |
|---|---|---|
| A host worker's Bash command: recorded by the hook with its output and the agreement in force | `cmd/pw/guard.go:51`, `internal/api/calls.go:23`, `internal/api/calls.go:58` | fits |
| A hook record's exit code | `cmd/pw/guard.go:51` | gap: the hook sends none, so a failed command reads like one that worked. |
| Read, Edit and Write of a host worker | `cmd/pw/guard.go:48`, `internal/api/runs.go:256` | gap: not recorded; only their counts reach the run's cost record. |
| A command when the core does not answer | `cmd/pw/guard.go:63`, `cmd/pw/x.go:101` | gap: it still runs and leaves no record. |
| Who may write a call record | `internal/api/server.go:90`, `internal/runner/step.go:175` | gap: any run token may, and a worker holds its own in `PW_TOKEN`, so a worker can post a call it did not run and cite it. |
| Which connection a call ran as | `internal/api/calls.go:39` | gap: guessed from the command's words against the step's `uses`; a command of a step with no `uses` is recorded with no connection. |
| Evidence: a worker's and the Mayor's citations must be call ids of that step or Work, or nodes that exist | `internal/plan/result.go:73`, `internal/api/runs.go:97` | fits |
| `pw x`: the overseer's session runs one command as a connection; refusals are recorded too | `cmd/pw/x.go:75` | fits |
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
| How a Work ends: answered, unanswered, stopped | `internal/flow/work.go:78` | gap: there is no verified end; an answer is the end. |
| An answer that asks the overseer to act (merge, approval, direction) | `internal/flow/work.go:446` | gap: it waits for the overseer to type done, not for the pull request to merge or the alert to clear, and then verifies nothing. |
| That wait with no reply | `internal/flow/work.go:449` | gap: the timeout is ignored; after 30 days the Work ends `answered`. |
| The finding goes (the watch stops printing its key) | `internal/flow/work.go:270`, `internal/flow/work.go:285` | fits (ends a wait and the Work, reason `gone`) |
| The "investigate or done" gate: a finding with no responder asks the overseer | `internal/flow/work.go:266` | gap: asked again each time the finding comes back; 30 days of silence ends it `unanswered`. |
| A finding that comes back after its Work ended | `internal/flow/work.go:142`, `internal/flow/work.go:236` | gap: a new Work (id `_n+1`) starts that does not read the last Work's node; only `pw again` puts it first. |
| `pw again` on a finished Work: the new Work reads the old node and the words first | `internal/flow/work.go:236`, `internal/flow/work.go:677` | fits |
| A Work's end into knowledge: a log line on `work/<id>` and on each node it concerns | `internal/flow/knowledge.go:74` | fits |
| A Work reads knowledge first: its nodes or the top 3 found, and the best playbook | `internal/flow/knowledge.go:37`, `internal/flow/playbooks.go:41` | fits |
| An answer must say what the town learned (a playbook, or none with why) | `internal/plan/result.go:144` | fits |
| A stopped Work (`pw end`, `pw clear`) | `internal/flow/work.go:615` | gap: it writes nothing to knowledge; what its runs found is only in the record. |
| `later`: the Work sleeps 1 min to 7 days, then judges again | `internal/flow/work.go:335` | fits |
| A watch header's `passes:` | `internal/watch/watch.go:110`, `internal/watch/output.go:21` | gap: parsed and validated, read by nothing; the responder never runs again as a finding changes. |
| The Doctor repairs a connection; a watch waits on a broken connection instead of failing | `internal/doctor/health.go:136`, `internal/runner/watch.go:44` | fits |
| A step whose runner is missing asks the overseer to start it | `internal/flow/runs.go:393` | fits |

## Counts

| Principle | fits | gap | does not belong |
|---|---|---|---|
| 1. Delegated authority | 9 | 13 | 1 |
| 2. Earned confidence | 5 | 7 | 0 |
| 3. Accountable | 7 | 10 | 0 |
| 4. Owns the outcome | 8 | 7 | 0 |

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
| Knowledge search ranking (words, fuzzy, vectors) | `internal/know/find.sql` | keep. |
| `pw know dump`, `load`, `import` | `internal/know/dump.go`, `internal/know/import.go` | keep. |
| Agent names for runs | `internal/flow/runs.go:138` | keep. |
| `pw clear`: deletes the readable ids of Works, runs and items | `internal/api/spend.go:97` | keep, but check: after it, `work/work-7` in knowledge no longer leads to its records. |

## Measures

Each is computable from `town.record`, `knowledge.*` or DBOS today, or with the small addition
named. Records older than `limits.record_days` are folded into day totals, so counts run over that
window.

| # | Measure | Principle | Query, or what is missing |
|---|---|---|---|
| 1 | **Asked twice**: finding keys whose Works asked the overseer in more than one Work, over keys that asked at all. Lower is better. | 4 | `select w.name, count(distinct u.work) from town.record w join town.record u on u.work = w.work and u.kind = 'unit' and u.name = 'ask' where w.kind = 'work' group by w.name having count(distinct u.work) > 1` |
| 2 | **Came back after an answer**: Works of a watch that ended `answered` whose key started another Work later. Lower is better. | 4 | `select count(*) from town.record a where a.kind = 'work' and a.labels->>'outcome' = 'answered' and a.labels->>'source' = 'watch' and (exists (select 1 from town.record b where b.kind = 'work' and b.name = a.name and b.at > a.at) or exists (select 1 from town.work t where t.key = a.name))` |
| 3 | **Ended verified vs ended at a hand-over**: answered Works closed by their finding going, over those closed by the overseer typing done or by the 30-day timeout. | 4 | Missing: the work record keeps no action and no closer. Add `labels.action` (none, merge, approval, direction) and `labels.closed` (gone, done, timeout) in `finish` (`internal/flow/work.go:614`). Today only `labels.reason = 'gone'` is countable. |
| 4 | **Unrecorded actions**: per worker run, Bash calls in its cost record minus its call records, plus its Edit and Write calls. Target 0. | 3 | `select c.run, coalesce((c.measures->>'tool:Bash')::int, 0) - (select count(*) from town.record k where k.kind = 'call' and k.run = c.run) as bash_unrecorded, coalesce((c.measures->>'tool:Edit')::int, 0) + coalesce((c.measures->>'tool:Write')::int, 0) as writes_unrecorded from town.record c where c.kind = 'cost' and c.name = 'worker'` |
| 5 | **Calls outside a grant**: worker calls recorded with no connection, and calls a never list refused, over all worker calls. | 1 | `select count(*) filter (where labels->>'connection' is null), count(*) filter (where labels->>'refused' = 'yes'), count(*) from town.record where kind = 'call' and name = 'worker'` |
| 6 | **Playbook hold rate**: per playbook, reports that it held over all reports. The input an earned level would be computed from. | 2 | `select node_id, count(*) filter (where text like '%: it held%'), count(*) filter (where text like '%did not hold%') from knowledge.entries where section = 'log' and node_id like 'playbook/%' group by node_id`. Better: a `worked` label on the unit `learn` record (`internal/flow/work.go:465`), so it is not parsed from text. |
| 7 | **Corrections**: `pw again` and inbox replies that stopped or replaced the Mayor's steps, per watch. A miss, which should move confidence back. | 2 | `again` is countable now: `select count(*) from town.record where kind = 'control' and name = 'again' and labels->>'outcome' = 'done'`. Missing: a control record names no Work (`internal/api/controls.go:22`), and an inbox reply leaves no record; add the Work id to the control record and a control record per reply. |
| 8 | **Acted on silence**: asks that timed out and the Work went on with an assumption. | 1, 2 | `select count(*) from town.record where kind = 'unit' and name = 'ask' and labels->>'outcome' = 'timed-out'`. Missing: which kind of ask it was (question, more, done, investigate); add `labels.ask` in `works.ask` (`internal/flow/work.go:514`). |

## Surprises

Places where the code contradicts `README.md`, `CONSTITUTION.md` or its own words.

| What is said | Where it is said | What the code does |
|---|---|---|
| "nothing paid for is paid twice" | `README.md:32` | An agent run is recovered up to twice, and a recovery runs the paid Claude run again (`internal/runner/step.go:48`). |
| "Every command is recorded"; the record holds "every command, with its output" | `README.md:24`, `README.md:77` | Watch scripts, Read/Edit/Write, Doctor repairs and commands run while the core is down leave no call record (`internal/runner/watch.go:72`, `cmd/pw/guard.go:48`, `internal/doctor/health.go:185`, `cmd/pw/x.go:101`); a hook record has no exit code (`cmd/pw/guard.go:51`). |
| The Doctor "says plainly when one can write" | `README.md:28` | Only kubectl logins are asked (`internal/doctor/health.go:149`). |
| A connection is "the town's own login"; "the login is the only hard limit" | `README.md:69`, `README.md:74` | A tool with no connection runs as the overseer's own login (`internal/runner/local.go:48`, `internal/runner/step.go:128`); kubectl and gcx logins are copies of the overseer's contexts (`internal/town/connection.go:22`). |
| "Nothing that gives the town more reach happens without your yes" | `README.md:63` | A host worker can read the session token and give that yes itself (`internal/town/init.go:33`, `cmd/pw/client.go:26`). |
| "The town acts under its own identity" | `CONSTITUTION.md:14` | Workers are told they are the overseer to the outside world (`assets/skills/worker/SKILL.md:4`, `internal/town/config.go:104`). "Where the town stands" does not list this. |
| "Every action is recorded by the town, not by the agent's own report" | `CONSTITUTION.md:42` | The worker's own run token may post call records (`internal/api/server.go:90`). |
| `pw stop --all` refuses "your session's own tool calls too" | `cmd/pw/stop.go:19` | Stored (`internal/api/spend.go:29`), never checked by `pw x` (`cmd/pw/x.go:75`). |
| The responder "runs again, up to the header's passes" | `internal/watch/output.go:21` | Nothing reads `passes` (`internal/watch/watch.go:110`). |
| "Human is the writer of everything that comes through the Mayor's token" | `internal/know/nodes.go:30` | Knowledge writes take the session's token only (`internal/api/know.go:69`). |
| A Work's id is `work:<key>:<n>` | `internal/store/migrations/0001_town.sql:130` | It is `work_<hash>_<n>` (`internal/flow/work.go:146`). |
