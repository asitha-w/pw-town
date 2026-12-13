# Using a town

How a town runs from day to day: what starts work, the commands, connections and health. The
person talks to the town through the `/pw` skill in their Claude Code session
([`assets/skills/pw/SKILL.md`](../assets/skills/pw/SKILL.md)), which runs these commands for them.
Every command takes `--help`, and `pw --help` built from this checkout is the truth.

## A Work, from finding to verified

```
  watch script ── finding ──▶ Work ── goal ──▶ Mayor ── plan, or a playbook
  (no model)                                     │
                                  ┌──────────────┼──────────────┐
                                  ▼              ▼              ▼
                               worker         worker         worker   (no login; pw x only)
                                  └──────────────┼──────────────┘
                                                 ▼
                                    the Mayor judges ──▶ answer ──▶ you, when it needs you
                                                 ▼
                     follow, reads only: pull request merged? finding gone? ──▶ verified
```

- A **watch** is a script you approve as text. It runs on a schedule on a runner and prints
  findings, with no model. A new finding starts a **Work**: one durable workflow from the finding
  to what the town learned. Your question (`pw ask`) and a **job** on its schedule start one too.
- The **Mayor** (Claude) plans the Work, or follows a reviewed **playbook**; **workers** (Claude)
  carry out its steps. A worker reaches a system only through the broker, `pw x`
  ([`design/door.md`](design/door.md)).
- When a Work needs you it waits: an item in your **inbox**, with the replies it takes.
- After the answer the Work follows through by itself, with reads and no model, and ends
  **verified** when its proof shows; a finding answered with nothing to do is **settled**
  ([`design/following-through.md`](design/following-through.md)).
- What the town may change on its own is the level its playbook earned
  ([`design/levels.md`](design/levels.md)); above it, a worker asks you leave for one command.
- A Work can instead run as a **citizen** (`pw ask --citizen "<question>"`, or `# citizen: yes` in
  a watch's header): one agent decides each move and is woken fresh from a ledger the town wrote.
  The planned Work stays the default ([`design/citizens.md`](design/citizens.md)).

## Commands

| To | Commands |
|---|---|
| every day | `now` (`--line`: one line), `inbox`, `reply`, `ask`, `show`, `say`, `again`, `end`, `stop`, `start`, `know` |
| watches, jobs and roles | `define`, `list`, `pause`, `resume`, `fire`, `retire` |
| the town itself | `init`, `up`, `down`, `doctor`, `config get\|set\|validate\|diff\|apply\|add-runner\|restart-runner\|runner-token\|revoke-runner`, `connection add\|login\|check`, `secret claude`, `skill install`, `x`, `clear`, `version` |
| a runner on another machine | `runner join`, then `runner --dir <folder>` ([`../INSTALL.md`](../INSTALL.md)) |

Agents and the town's own processes also run `result`, `question`, `wait`, `core` and `runner`;
help does not list them.

```sh
pw ask "why do pods in shop restart?"     # a Work; prints its id (work-7)
pw ask --citizen "why is web down?"       # the same, run as a citizen
pw show work-7                            # its state and its story so far, in order
pw define crashloops.py                   # try a watch once; approve it with pw reply item-5 approve
pw now                                    # what needs you, what is wrong, what is running
pw again work-7 "it was the other cluster"  # a mistake in the town's work is never fixed by hand
pw stop                                   # the kill switch: every agent run stops now
```

Ids are a word and a number: `work-7` a Work, `item-4` a wait in your inbox, `run-12` a run,
`watch-3` a watch, `job-1` a job, `role-2` a role, `connection-3` a connection's agreement,
`record-812` a record. `pw show <id>` shows what any id names; `pw show playbook/<slug>` a
playbook's level and its evidence.

A docker runner (the `workers` runner) runs one agent run at a time, the Mayor's turns and the
workers' steps alike: the steps of one round run one after another. For runs side by side, give
the runner more instances, `count: 3` in its entry of `runners:` in town.yaml; each is a container
of its own.

The town's page (its address is at the end of `pw now`) is read-only and bound to `127.0.0.1`. Its
Documentation tab is the manual, written against the live town.

## Connections

A connection is a tool, a login the town holds for it, and where it points: a kubectl context, an az
login, a gh login, a Grafana (gcx) context. An az or gh login is the town's own (`pw connection
login`); a kubectl or gcx login is a copy of one of your contexts (`pw connection add`), so give it
a context made for the town. Its login stays with the runner that holds it (`runner:`,
the local runner by default) and never enters a container.

| Part | What it is | What holds it |
|---|---|---|
| the login | What is possible at all. Give the town the weakest login that does the job. | The system itself. |
| the step's `uses` | Which connections a worker may ask for. | The broker: any other connection is refused. |
| the agreement | Your words for what a worker may do: "open pull requests, never merge". | The worker: it is in the brief of every step that uses the connection. |
| the floor | What no connection may be asked: commands that print a login, send it elsewhere, or run a program the worker wrote. | The broker, in code; town.yaml cannot open it ([`design/door.md`](design/door.md)). |
| the never list | Commands refused before they run: `gh pr merge`, `kubectl delete`. | The broker, on the command's words. |
| `namespaces` | A kubectl connection held to these namespaces. | The broker, on the command's words; RBAC on the login is the hard limit. |
| `changes` | What a change through it counts as: `none` (read only, the default), `propose` or `finish`; `reads` adds reads of its own. | The broker, against the Work's level ([`design/levels.md`](design/levels.md)). |
| the record | Every brokered command and how it went, under the agreement in force. | The town's database, written by the town. |

Read this before you connect anything that can write: an agreement is a promise kept by a model,
and a never list matches words. A login that can write can be asked, through the broker, to write.
A connection reaches what its login reaches, and what a command prints is the worker's.
[`../SECURITY.md`](../SECURITY.md) has the rest.

## Health

`pw doctor` checks this machine, the town (core, database, runners, queues, watches, spend, disk)
and every connection: that it logs in and reaches its system, and, for a kubectl login, whether it
can write. It also runs by itself when the town starts, every hour, and before a watch ticks for
the connections that watch names in its header. Every run is kept as a health report on the
page's Health tab.

A connection can carry a repair command, for what is safe to run unattended:

```sh
pw config set connections.grafana.repair "sh ~/bin/grafana-port-forward.sh"
pw config apply
```

When the check fails, the Doctor runs the repair once and checks again. A connection that is still
unreachable is one problem named by the connection, and the watches that need it wait for it
instead of failing.
