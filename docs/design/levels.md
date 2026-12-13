# Earned levels

Inside what the operator delegates, the town starts by asking and moves to acting on its own
record, per kind of job; a miss moves it back. This page says how `pw` does that, and what it still
does not stop. It replaces the town-wide `autonomy` switch.

## Three levels, per playbook

| Level | The town may | A Work is at it when |
|---|---|---|
| look | read and report | always; a Work with no playbook, or one that is only help (below), is at look |
| propose | also make changes a person reviews before they take effect: a branch, a pull request, a comment | its playbook's current version is reviewed by the operator |
| finish | also make changes that take effect directly: apply to a cluster, restart a workload | propose, and `levels.finish_after` (3) Works on that version ended well since the last miss |

A kind of job is a playbook. A Work runs on the playbook that matched its goal when it started
(`internal/flow/playbooks.go`); its row keeps the playbook's id and **version**, and its record when
it ends keeps both with how it ended.

**A strong match.** Which playbook is found is Town knowledge's search, and its score only ranks:
a goal that shares one word with a playbook tops it when nothing shares more. So the score picks a
candidate, and the playbook's own `when` says whether it is the job: the match is strong when its
`when` names the watch whose finding started the Work, or when every word of its `when` is in the
goal (Postgres's English words: `pods` is `pod`). Anything else is weak, and a playbook with no
`when` is always weak. A weakly matched playbook is **help**: the Mayor reads its text, but the Work
runs at look, its row keeps the playbook as help with why, and its record keeps the reason (label
`help`: "matched playbook X weakly: its level is not used (…)") and no playbook, so the Work counts
neither way for it, and the Mayor's report on it is not written to the playbook unless the report
says `fit: true` and a step of the Work's plan that names the playbook finished. The same sentence
is the level's evidence on every call the Work makes. When
the Mayor's judge turn reports `fit: false` on the Work's playbook (it was another job that shared
its words), the playbook becomes help from that answer on: the Work's later calls are at look, its
misses and its end count neither way, and its record says why (`help`).

**The version** is a hash of the playbook as written: title, state and the fields `when goal steps
limits cause body` (`know.PlaybookVersion`). It is computed, never stored, so no writer can set it.
Any change to those starts a new version, with no review and no outcomes of its own.

**Reviewed** means the operator reviewed that version: a row of `knowledge.reviews`, which only the
session writes (`pw know set playbook/<slug> reviewed=true`). It is not a field, so neither the
Mayor nor a file can give it. How the mark is kept, and what putting back an earlier text does to
it: [`knowledge.md`](knowledge.md#the-review-mark).

**The level** is computed by code (`flow.Standing`) every time it is needed, from the record only:

1. Not reviewed (or the Work's version is no longer the current one): look.
2. Else walk the outcomes on this playbook and version in time order, starting at propose with a
   count of 0. A good outcome adds 1; at propose, a count of `finish_after` makes it finish; at
   look, one good outcome makes it propose again and the count starts over. A miss drops one
   level and the count starts over.

So a miss at finish leaves propose until `finish_after` more good outcomes; a miss at propose
leaves look until one good outcome. A good outcome is a Work on the version that was not sent
back before it ended and either

- ended `verified`: it changed something (a pull request that merged, or a change through the door)
  and its proof showed, with no one asked: the watch's finding went, or the step's `verify` read
  showed what it should ([`following-through.md`](following-through.md)), or
- ended `answered`, carried no change, and asked the overseer to act and was closed by their `done`.

A change with no proof counts neither way: a Work that changed something and had nothing to wait
on ends `answered`, closed `unverified`, and a Work whose done wait got no reply ends `unanswered`
(closed `no-reply`). A Work that changed nothing and asked nothing counts nothing either. The
reason is that finish lets the town change things directly, and only a change that was shown to
work, or one a person said was done, is evidence that the playbook's changes are safe to make; a
run of "nothing to do" says nothing about that.

A miss is `pw again` on a Work of the version (a live one waiting, or a finished one: its control
record), or a `miss` record the town writes by itself when following through: `unmerged` (the pull
request closed unmerged), `stuck` (landed, but no proof by `follow.tell_after`), `came-back` (a
verified finding back within `follow.came_back` with the same details; the same key with other
details is a new job). Each names the Work, the playbook and the version. When the town writes each
one: [`following-through.md`](following-through.md).
A miss counts at its time: `pw again` on a Work that ended well leaves the good outcome it counted
when it ended, so one miss drops one level, never two.

Standing does not age. A version's level is counted from its whole history: upkeep folds
records older than `limits.record_days` into day totals, but keeps the ones a level is counted from
(each Work's end, each miss, each `pw again`, each call that changed something, its exit code a
label no upkeep clears), so no level rises because a miss or a change went out of the record. A
version starts over only when its playbook changes: a new version.

## Delegation sets the ceiling, per connection

Each connection says what a change made through it counts as: `changes: none | propose | finish`
in town.yaml, `none` by default. `none` is read only: a change is refused always, at every level,
with or without leave. The operator may also name extra reads on a connection, `reads:`, each a
command's first words (`kubectl exec -n db pg-0 -- pg_isready`): a command that begins with exactly
those words is a read, whatever words follow them. Name only a program that changes nothing
whatever it is given: `psql -c`, `sh -c` or any client that takes a statement makes every
statement a read, a change included. A kubectl connection may be held to namespaces, `namespaces:`
([`door.md`](door.md#namespaces)). All three are part of the agreement on record
([`door.md`](door.md#the-agreement-on-record)).

## Read or change, per tool

Beside the floor, in code (`internal/guard/reads.go`). Anything not known to be a read is a change.

| Tool | Reads |
|---|---|
| kubectl | `get describe logs top events explain version api-resources api-versions cluster-info diff wait`, `auth can-i`, `auth whoami`, `rollout status`, `rollout history`. Not `exec`, `attach`, `debug`, `cp`, `run`: they can do anything. |
| gh | `status`; `search …`; `<group> view\|list\|diff\|checks\|status`; `gh api` with no method other than GET (`-X`, `--method`, in every form), no field (`-f -F --field --raw-field --input`) and no method-override header |
| git | `clone fetch ls-remote` |
| az | a command whose last command word is `list show query version`; `az rest` with no method other than GET and no `--body` |
| gcx | `commands`, `help-tree`; a command whose second word is `list get query search show labels values` (`gcx metrics query`), or whose third is and whose second is not a change verb (`gcx alert rules list`, not `gcx dashboards delete get`) |

## Read or change, at the door

The last check of `call`, step `check` (`internal/flow/call.go`), after the ones
[`door.md`](door.md) lists, in order:

1. a read is carried;
2. a change through a connection with `changes: none` is refused;
3. a change asked by a Work itself while it follows through (caller `work`) is refused: it reads
   only;
4. the operator's own `pw x` is carried (the session is the delegator: level `operator`);
5. a change the Work has the operator's leave for (the same connection, argv and folder) is carried
   once: the check uses the leave up, and the runner, before it runs the command, reads again what
   it acts on and refuses it if that is not what the leave covers (below); its record names the
   leave;
6. a change is carried when the Work's level is at least the connection's `changes`;
7. else it is refused, with the rule: what it counts as, the level, why (reviewed when, good runs
   of how many, last miss), and how to ask.

The call record gets `labels.level` (look, propose, finish, operator), `labels.change` (yes, no),
`labels.leave` (the item that gave it) and in its body the evidence (`level`): playbook, version,
reviewed at, good, need, last miss. The record alone says why the town acted. Every question a Work asks is a unit
`ask` record with `labels.ask` (finding, limit, question, more, done, spend, plan, runner, leave,
merge, stuck), so what silence did is countable per kind.

## Asking replaces the switch

- `autonomy` is gone, and with it the question before each extra round (`more()`): the Mayor's
  rounds are bounded by `limits.max_rounds` and `limits.work_usd`, which ask when used up.
- The "investigate or done?" gate is gone: a watch's finding starts its Work at once, the Mayor
  planning (with the playbook, at its level; with none, at look) or its responder step running. A
  finding the watch marked `respond: false` still asks the operator first: `investigate` or
  `done`. A flood made only of such findings asks the same way instead of starting.
- A worker refused a change asks for leave: `pw question --leave <call> "<why>" --notes …`. The
  step parks and the Work, without a Mayor turn, asks the operator (`flow.WaitForPerson`, options
  yes and no): the command, the connection, what it counts as, the level and why, the worker's
  reason, and what the command acts on. Yes is kept on the Work (`state.leave`) and the step
  continues with it: the same command is then carried once, for that Work only, and the call
  record names the item. It never raises the playbook's level.
- What a leave covers is read by the runner when the change is refused, while the worker's folder
  exists (it is gone once the step parks), and kept on the refused call's record (`covers`): each
  file an argument names, or in a folder it names (but `.git`), by its path in the work folder
  and sha256, its text in the question when it is short; for `git push`, the trees of the commits
  it pushes that no remote has. Content, not ids: the continuation makes the same files and
  commits again in a new folder. A call the runner could not read gets no leave.
- Silence is no. A leave question that times out (`hitl.question_timeout`) is no, whatever
  `hitl.on_question_timeout` says. Other questions keep that setting: `assume` lets a worker or the
  Mayor go on with a stated assumption, which can no longer become a change, because the door
  holds the level whatever the Work assumes.

## In-flight Works

`flow.VersionTown` stays. The new path is behind `dbos.Patch(ctx, "levels")` at the top of a Work's
`live()`: a Work recorded past that point before this change replays the gate and `more()` as it
did, with the autonomy it recorded at start (the field stays in the recorded settings only for
that). Its row has no playbook, so its calls are at look: its changes go to the operator.

The rest adds no step to a recorded sequence: the level on a Work's start, the leave on a parked
step, the item on a reply, the level fields on a call, the closing on a Work's output and the match
score are new fields of recorded outputs, empty in old ones. The two steps of a leave question
(`leave:<call>`, `leave-given:<call>`) run only after a park that asked leave, which no old Work
recorded. The done wait records whether it timed out already, so an old Work waiting on done ends
with the right `closed` label.

A refused change measures what a leave would cover behind `dbos.Patch(ctx, "leave-covers")` in
`call`: a call recorded before it ends as it did. A leave given before it holds no covers and is
not used: the worker asks again.

## What this does not stop

- The read/change split is a word list, like the floor: a tool's new verb, or a read verb a plugin
  or server-side hook turns into a write, is misjudged until the list is read again. `reads:` is the
  operator's own words and is as wide as the program it names.
- The login is still the only hard limit. A level never adds reach a login lacks; a login that can
  do more than `changes` says is held back by this list only.
- Earned is only as good as the operator's judgement: one who marks every playbook reviewed and
  never sends a Work back gives the town finish on a record that means nothing. Verified is only as
  good as the proof: a watch that stops printing a finding for another reason (it broke, its scope
  changed) makes a Work verified, and a `verify` read the worker wrote can show something weaker
  than the fix.
- A strong match is still words: a goal that holds every word of another job's `when`, or a
  watch named in a `when` it does not belong to, lands on that job's playbook and inherits its level.
  What bounds it: the match is made once, by code, when the Work starts, from the finding's summary
  or the overseer's question; the agent never picks it, the Mayor can only set it aside
  (`fit: false`), never raise one; and a `when` is part of the version, so the operator reviewed
  it. The search score stays on the record (`labels.match`).
- The hash binds the count to the text, not to what the text does: a playbook whose steps say
  "use the playbook's judgement" keeps its record as the systems it touches change.
- Leave covers one call of an exact argv, in one folder, on the files and commits the argv names,
  by content. It does not cover what the command reaches beyond them: the cluster's or the
  repository's state when it runs, or a file a named file refers to.
