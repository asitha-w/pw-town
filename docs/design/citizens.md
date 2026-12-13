# Citizens

An agent decides its next move from what it just saw, and durability is something it stands on.
This page says how a Work runs as a **citizen**: one agent that wakes, works, waits or finishes,
and is woken fresh from a ledger code wrote. It runs beside the planned Work, which does not change.

## The loop

```
start ─▶ wake ─▶ run (pw x, the Work's level) ─┬─ pw question ─────────── the operator ──┐
          ▲                                     ├─ pw question --leave ── yes / no ───────┤
          │                                     ├─ pw wait (pull request, gone, a time) ──┤
          └──────── a fresh agent ◀─────────────┴────────────────────────────────────────┘
                                                └─ pw result ─▶ the look (judge) ─▶ answer ─▶ follow (as planned)
```

`flow/citizen.go`, the workflow `citizen`. Its first step is the planned Work's (`startWork`: the
playbook and its level, the knowledge, the ledger's first line). Each **wake** is one agent run
(`<work>.citizen.c<n>`) on an agents queue, in the container, as a worker runs: the same skill
rules, the same `pw x`, the same work folder. It ends in one of four ways, each a recorded outcome:

| The citizen runs | The Work then | The next wake is told |
|---|---|---|
| `pw question "<q>" --notes …` | asks the operator directly (`flow.WaitForPerson`, kind `question`); no Mayor relay | their words, verbatim |
| `pw question --leave <call> …` | asks leave for the refused command, as a planned Work does (shared `leave`); a command the operator already refused for this Work is not asked again | given or not, and which item |
| `pw wait --pull-request o/r#n`, `--gone`, `--after 30m` | follows the pull request (shared `followPR`), waits for its finding's news, or sleeps | merged or closed, gone or still there, it is later |
| `pw result …` | the independent look, then the answer and following through, as planned | (a send-back is told as the judge's or operator's words) |

Every wait and every wake is a DBOS step, so a restart (`pw down`, `pw up`) resumes the workflow
where it was; a session of a model never is resumed. No Mayor plans; there are no rounds of
workers.

## The ledger

The Work's node `work/<work-n>` (`-2`, ... when that name is not its own; docs/design/knowledge.md) is the ledger. Code writes, at the end
of each wake and around each wait, from the record:

```
- 10:02:11Z started from ask ask/why is web down: why is web down. Playbook none (version -), level look
- 10:02:12Z wake 1: You are the first agent on this Work. Level look: no playbook: a Work with none is at look
- 10:03:40Z wake 1: kubectl get pods -n shop through kube: read, carried, exit 0 (call-01jf…)
- 10:03:55Z wake 1: kubectl set env deploy/web DB=db -n shop through kube: change, refused: a change through kube counts as propose; this Work is at look (…) (call-01jg…)
- 10:04:00Z wake 1 asked leave for call-01jg…: web reads the wrong database host. Its notes (the agent's own): ruled out OOM; next: set DB=db
- 10:04:01Z waiting (leave): An agent of this Work asks leave for one change it may not make on its own record:
- 10:20:00Z the leave wait closed: replied yes
- 10:20:01Z wake 2: Leave given (item-4): run exactly the same command again; the broker carries it for this Work only. Level look: no playbook: a Work with none is at look
- 10:21:00Z wake 2: kubectl set env deploy/web DB=db -n shop through kube: change, CARRIED, exit 0: it happened, never run it again (under leave item-4) (call-01jh…)
```

A call line has what was asked, through which connection, read or change, carried or refused (and
the rule's first words), the exit code and the call id: never output. The operator's words come in
full (`the overseer said: …`); `pw say` too. Each wake line names the level in force then. The
citizen adds only its notes, marked as its own. A fresh agent's prompt is the goal, the finding,
the playbook, the knowledge, its connections and level, then the ledger lines **with their age**
(`[14m ago]`), then what just happened, and the rules: a carried change happened and is never run
again; a read is a fact as of its age, read again before acting on live state older than 10
minutes; notes are a former agent's conclusions, weaker than calls. The record stays the evidence;
the ledger is its summary, in the file the operator reads.

## The independent look

Kept: the judge turn, as it exists. Before a citizen's answer is told or counted, one Mayor turn
reads the ledger and the result (`plan.CitizenJudgePrompt`) and gives a verdict: answer (told,
followed, counted, with its playbook report, as planned), more with `--reply citizen=…` (the
citizen is woken with what is wrong), ask (the operator, then the citizen), or later. The citizen's
own report is not evidence; a second reader with no stake in it is, and the Mayor is also where
playbooks are written from real work. A playbook gives no done rule today, so there is no rule path.
The follow-through after the answer (pull request, after-merge, proof, misses, settled) is the
planned Work's code, unchanged; a citizen's `after_merge` is refused: it waits for the merge itself.

## Bounded

- Each wake is one agent run: `run_usd` and the agent's `max_turns` (profile `citizen`, else
  `worker`). Before each wake, `work_usd`: reached, the operator is asked `more | stop`.
- Each wake is a gated unit: the kill switch holds the Work until `pw start`; a day limit asks.
- Judge send-backs count as rounds against `max_rounds`, as planned.
- **No progress**, told by code: a wake that failed, or that ran no command it had not run before
  and ended on the same thing as the wake before (the same question, wait, leave or result). Two in
  a row and the Work stops waking and asks the operator `more | stop`; silence is stop. A wake the
  kill switch stopped does not count.

## Shared, and new

Shared, called not copied: `startWork`, the door (a citizen's run token is a worker's to the broker:
`uses`, folder, floor, never list, namespaces, level, leave), `ask`/`wait`/`WaitForPerson`, the
leave question, `followPR`, `answer` and `follow` with `verify`, misses and settled findings,
`end`/`finish`, the ledger writer, `mayorTurn`, units and the gate. New: the workflow `citizen`,
the wake prompt and the judge prompt, `pw wait` (`POST /v1/runs/self/wait`), the citizen skill,
the record label `citizen`. Chosen per Work with one word: `pw ask --citizen "<question>"`, or
`# citizen: yes` in a watch's header. The default is the planned Work. `pw again` keeps the way.

## What a citizen does not do yet

Delegate to another citizen (out of scope). Hold connections per wake: it holds the watch's, the
playbook's steps', or else every connection the town offers. Run two things at once. Follow its
own playbook's `then` beyond one merge. Remember across Works except through knowledge.

## To retire the planned Work

Measured on the same jobs, the citizen must be no dearer, as often right, resume without repeating
a carried act or asking again, and pass every test the planned Work passes (levels, follow, settled,
misses, kill switch, spend). The planned Works parked then must have ended, since a recorded Work
replays only its own workflow; then the workflow `work` can start citizens, behind `dbos.Patch`.
