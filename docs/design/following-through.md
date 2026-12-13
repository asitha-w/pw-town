# Following through

Done means live, verified and the finding cleared, not a pull request; the town remembers its own
answers and does not ask twice. This page says how a Work follows its change to the end with code
and brokered reads, no model, and how a finding that was answered stays answered.

## Words

| Word | Means |
|---|---|
| settled | a watch's finding whose last Work ended with an answer while the finding was still there. While the watch prints it with the same details, it starts no Work. |
| following | the phase of a Work after its answer, while it waits on its change: a pull request to merge, then its proof. |
| verified | how a Work ends when its change landed and the proof was seen. |
| miss | a record (kind `miss`) that counts against the playbook version a Work ran on. |

## A Work after its answer

The Mayor's answer (or the done rule) ends the thinking. What follows is code (`flow/follow.go`):

```
answer ─┬─ nothing changed, nothing asked ───────────────────────────── ends answered (watch: settled)
        ├─ asks approval or direction (no pull request) ── done ─────── ends answered, closed done
        │                                                └ silence ──── ends unanswered, no-reply
        └─ a pull request, or a change carried ─▶ following
following: pull request open ── merged ─▶ [after_merge step] ─▶ verifying
                             └─ closed unmerged ─────────────────────── ends answered, closed unmerged (miss)
           verifying ── watch: finding gone ─────────────────────────── ends verified, closed gone
                     ── verify read shows what it should ────────────── ends verified, closed shown
                     ── no proof to wait on ─────────────────────────── ends answered, closed unverified
```

- **The pull request** is in the worker's result, not in prose: `pull_request: {repo, number,
  after_merge}`. The core refuses a result whose pull request is not in the output of a change this
  step's attempt made (`gh pr create` printed its URL), so the record, not the agent, says it
  exists. The Work checks it with a brokered read, `gh pr view <n> --repo <repo> --json
  state,mergedAt,url`, through the gh connection the step held, every `follow.every`. The broker
  carries only reads for the Work itself (caller `work`): it can never change anything.
- **The merge item** is a wait (`flow.WaitForPerson`, ask kind `merge`) opened when following
  starts, with the answer and one reply, `again`. It checks the pull request on its timer and closes
  by itself when it merges or closes. The operator never types `done`.
- **after_merge**: the step that opened the pull request names what to do once it merges (the
  playbook's next step: "apply what was merged"). It runs as one more worker step with the same
  connections and role; the broker holds the Work's level and asks leave above it, as levels.md
  says. No after_merge: straight to verifying.
- **The proof.** A watch's Work: its watch stops printing the finding (the news `gone`). Any other
  Work: the worker's `verify: {connection, command, shows}`, a brokered read whose output must
  contain `shows`, run every `follow.every`. A Work that changed something and has neither ends
  answered, closed `unverified`, and counts neither way.
- **Telling once.** A pull request still open after `follow.tell_after`: the merge item is replaced
  once by one that says how long it has waited. A change landed (merged, or carried) and no proof
  after `follow.tell_after`: one item (`again`) says so plainly, and a miss `stuck` is written; the
  Work keeps waiting and the item closes by itself when the proof comes. Nothing is asked again
  after that, and nothing ends the Work for silence: the operator ends it with `pw end`.
- **pw again** on an open merge or stuck item sends the Work back for another round, as on the
  old done wait.

## Settled findings

`town.settled`, one row per finding key: the watch, a hash of the finding's summary and details as
the watch printed them, the Work that settled it, its answer and when, and the last run that
printed it. Written in the transaction that ends the Work: a watch's Work that ended answered (any
closed but gone) or that the operator let go (a quiet finding replied done), with its finding still
there. Each tick reads the watch's rows (one query, by an index): a printed finding whose hash
matches is counted (`settled` on the run's record) and starts nothing; a row whose finding was not
printed, or printed with other details, is deleted, and a changed finding starts a Work as any new
one. Starting any Work of the key deletes its row, so `pw again` on the settled Work starts one.
A Work that carried a change never settles: it follows until verified, closed or ended. The one
exception is a pull request closed unmerged: the overseer said no to that change, so the finding
settles and is not proposed again until its details change.

A finding that starts a Work after an earlier Work of its key ended gives the new Work that Work's
knowledge node first. When the earlier Work ended verified less than `follow.came_back` ago and
the finding is back with the same details it fixed (the hash above, which a watch's Work keeps on
its record as the label `hash`), the new Work is marked `came_back` and a miss `came-back` is
written for the earlier Work's version. The same key with other details is a new breakage, not the
fix failing: it starts a Work like any other and writes no miss.

## Timers

| Setting | Default | What |
|---|---|---|
| `follow.every` | 10m | how often the Work reads its pull request or its verify read |
| `follow.tell_after` | 24h | an open pull request, or a landed change without proof, is told to the operator once after it |
| `follow.came_back` | 7d | a finding back within it after a verified end, with the same details, is a miss |

Waiting for the finding to go is DBOS `Recv` on the Work's news, with no model and no read. The
pull request and verify checks are a brokered read on a DBOS timer inside the wait.

## Outcomes and levels

`flow.Standing` still computes a level from the record only. A **good** outcome is a Work on the
version that was not sent back before it ended and either ended `verified`, or ended `answered` closed `done`
having carried no change (a person said a hand-over was done). A **miss** is `pw again` (its
control record) or a record of kind `miss`: `unmerged` (a pull request closed unmerged), `stuck`
(landed, no proof after `follow.tell_after`), `came-back` (the same details back). A Work that carried a change and was not
verified, and a Work that changed nothing, count neither way. The work record keeps `outcome`,
`closed`, `pull_request` (`owner/repo#n`), `changed`, `came_back`, a watch's finding's `hash` and the
measure `asks`. A Work recorded before `hash` was kept has none, so its finding coming back writes
no miss.

## A known job needs no planning turn

When the playbook that matched strongly (levels.md) is reviewed for its current version and has exactly one step, the
Work runs that step at once: its task with the playbook's text, the finding, and the step's `uses`
and `role` (a watch's connections and role when the step names none). Kept: the judge turn (or the
plan's done rule) looks at the result before anything is told or counted, because the worker's own
report is not evidence. An unreviewed playbook, one with several steps, and a Work sent back are
planned by the Mayor as before.

## In-flight Works

`flow.VersionTown` stays. `dbos.Patch(ctx, "follow")` at the top of `live()`, after the levels
patch: everything new (following, the wait checks, a finding going before the answer) runs only in
Works that started after the upgrade. A Work recorded before it (one parked in the old "reply done"
wait) replays the old path, which now ends `unanswered` (reason `no-reply`) when nobody replies
instead of `answered`; its steps are the same.
The direct playbook plan is an output of the recorded first step, the settled check and the miss
of a tick are inside the recorded `works` step, and the wait's timer runs only in Works past the
patch, so no other recorded sequence changes.

## Removed

The 30-day done wait for a pull request (`DoneTimeout` now only bounds approval and direction
answers), and the rule that a Work that carried a change and ended answered is good.

## What this does not do

- A worker that opens a pull request and does not name it in `pull_request` is not followed: its
  answer falls back to the done wait. Only GitHub pull requests are followed.
- The verify read is the worker's choice: a weak one (it shows a word that is always there) proves
  little. The record shows what was read and what it showed.
- A flood Work never settles; its keys start Works when the flood ends.
- `pw again` on a Work that is following with no item open is refused as busy: `pw end`, then
  `pw again` the finished Work.
- A playbook step's `then` is still read only by the Mayor; the town carries one after_merge step,
  not a chain.
