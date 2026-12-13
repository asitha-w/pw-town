# pw-town

**A platform watch with AI on call.** Scripts watch. Models only think when something's wrong.

`pw` runs a small, self-hosted town of agents that watches your platform, finds out why something
is wrong, and hands you the answer or a pull request. It is built for one platform engineer: you
stay in your own Claude Code session, and the town does the legwork. You decide.

Product page: https://asitha-w.github.io/pw-town/

What the town is held to: [`CONSTITUTION.md`](CONSTITUTION.md).

## How it keeps watch

Cheap when it's quiet, careful when it's not.

1. **Zero-cost loops.** Watches and the Doctor are plain scripts and fixed commands you approve as
   text. They run all day without calling a model; the model is paid only when a script finds
   something, and spend limits cap it.
2. **Agents think where there is nothing to steal.** The Mayor and every worker run in a container
   that holds no login. A local runner on your machine holds the logins and runs watches, the
   Doctor and the commands workers ask for; a remote runner on another machine can hold some
   logins and carry their commands, dialing out to the town with a credential of its own. No model
   runs there.
3. **One broker for every outside command.** A worker asks (`pw x`); the town checks the command
   against the connections its step holds and their never lists, records it, runs it with that one
   login and records how it went. The agent never records its own calls.
4. **The second time is cheaper.** Answers go into a knowledge graph that every agent searches first.
   It is Markdown files in the town folder's `knowledge/`, a git repository: one file per node, one
   commit per write, naming who wrote. Read it, edit it by hand, `git clone` it; Postgres holds only
   an index of it. Each Work keeps its own node from its start. The Mayor writes playbooks from real
   work; you mark them reviewed (`pw know set playbook/<slug> reviewed=true`), and that mark lives
   in the record, not in the file.
5. **Levels are earned.** A playbook's level (look, propose, finish) is computed from the record:
   reviewed by you is propose; a few Works on that version that ended well with no `pw again` since
   is finish. Each connection says what a change through it counts as (`changes`, read only by
   default), and the broker carries a change only when the Work's level reaches it. Above it, the
   worker asks you for that one command. [`docs/design/levels.md`](docs/design/levels.md)
6. **The Doctor.** Checks every login, says plainly when one can write, and repairs what it can,
   such as a dropped port-forward. No model.
7. **Durable execution, on DBOS.** Every Work, agent run and watch run is a
   [DBOS](https://github.com/dbos-inc/dbos-transact-golang) workflow in Postgres. A restart picks up
   where it stopped: nothing finished runs again, nothing paid for is paid twice, and a wait for you
   survives anything.

## How it works

Six steps. You show up for one of them, and only when the town needs you.

```
  1 something looks off       2 a Work starts            3 the Mayor plans
  ┌──────────┐                ┌──────────┐             ┌──────────┐
  │ watch.py │ ── finding ──▶ │   Work   │ ── goal ──▶ │  Mayor   │
  └──────────┘     $0         └──────────┘             └────┬─────┘
                                                             │ plan, or a playbook
                                              ┌──────────────┼──────────────┐
                                              ▼              ▼              ▼
                                         ┌────────┐     ┌────────┐     ┌────────┐
                                         │ worker │     │ worker │     │ worker │  4 workers check
                                         └───┬────┘     └───┬────┘     └───┬────┘    read-only
                                             └──────────────┼──────────────┘
                                                            ▼
                                                  ┌──────────────────┐
                                                  │ answer, in inbox │ ──▶ [ you decide ]  5
                                                  └────────┬─────────┘
                                                           ▼  reads only, no model
                                        ┌─────────────────────────────────────┐
                                     6  │ follow: merged? the finding gone?   │ ──▶ verified
                                        └─────────────────────────────────────┘
```

- **Watches** are plain scripts you approve. They run on a schedule and print findings. No model.
- A new finding starts a **Work**: one durable workflow from the finding to what the town learned.
  Your question (`pw ask`) and a job on its schedule start one too.
- The **Mayor** (Claude) plans the Work; **workers** (Claude) carry out its steps with the
  real tools: `kubectl`, `az`, `gh`, `gcx`, `git`.
- When a Work needs you it waits: an item in your **inbox**, with the exact reply. Nothing that gives
  the town more reach happens without your yes.
- After the answer the Work **follows through** by itself, with reads and no model: a pull request
  until it merges (its inbox item closes by itself), then what comes after the merge, then the
  proof: the finding gone, or a check showing the fix. Only then does it end **verified**, and only
  verified changes earn a playbook more reach. A finding answered with nothing to do is **settled**
  and starts no new Work until it changes.

A Work can also run as a **citizen** (`pw ask --citizen "<question>"`, or `# citizen: yes` in a
watch's header): no plan and no Mayor planning turn; one agent decides each move from what it just
saw, and ends its run by finishing, asking you, asking leave, or waiting (for a pull request, its
finding to go, a time). The Work waits durably and wakes a fresh agent, which goes on from the
ledger the town wrote from its record: every command with whether it was carried, every wait, your
words. The Mayor still looks at its answer before you are told, and the follow-through is the same.
It is the experiment of step 5 of the constitution's gaps; the planned Work stays the default.
[`docs/design/citizens.md`](docs/design/citizens.md)

Built in Go on Postgres and DBOS. Runs on Linux and macOS.

## How the town reaches your systems

The town is rings around one core; only the core opens the database for a call.

```
   your machine                                         any machine (optional)
  ┌──────────────────────────────────────────┐         ┌───────────────────────┐
  │ Docker: core + Postgres ◀──── workers    │  https  │ remote runner         │
  │          ▲   (record, DBOS)   (no login) │◀────────│ logins it holds,      │
  │          │ API                           │ dials   │ its own credential    │
  │ local runner: logins, watches, Doctor    │  out    │ no database, no files │
  └──────────────────────────────────────────┘         └───────────────────────┘
```

Each connection is held by one runner (`runner:` in town.yaml, the local runner by default), and
only that runner carries its calls. [`docs/design/rings.md`](docs/design/rings.md)

A **connection** is a tool, the town's own login for it, and where it points: a kubectl context, an
az login, a gh login, a Grafana context. Its login stays on your machine, in the town folder, and
never enters a container.

A worker thinks in a container with no login. It reaches a system only by asking the town's
broker: `pw x --connection <name> <tool> <args…>`. The core checks the request, records it, and the
runner that holds the connection (your local runner, or a remote one) runs it with that
connection's login and no other, without a shell, then the core
records how it went. [`docs/design/door.md`](docs/design/door.md) has the whole path.

| Part | What it is | What holds it |
|---|---|---|
| the login | What is possible at all. Give the town the weakest login that does the job. | The system itself. |
| the step's `uses` | Which connections a worker may ask for. | The broker: any other connection is refused. |
| the agreement | Your words for what a worker may do: "open pull requests, never merge". | The worker: it is in the brief of every step that uses the connection. |
| the floor | What no connection may be asked: commands and options that print a login, send it elsewhere, or run a program the worker wrote (`kubectl config`, `gh auth token`, `--kubeconfig`, `az rest --resource`). | The broker, in code; town.yaml cannot open it. |
| the never list | Commands refused before they run: `gh pr merge`, `kubectl delete`. | The broker, on the command's words. |
| `changes` | What a change through it counts as: `none` (read only, the default), `propose` or `finish`. A change is any command the broker does not know to be a read; `reads` adds a connection's own. | The broker, against the Work's level; your yes carries one command for one Work. |
| the record | Every brokered command, with its output, under the agreement in force. | The town's database, written by the town. |

Read this before you connect anything that can write:

- An agreement is a promise kept by a model, not a lock, and a never list matches words. A login
  that can write can be asked, through the broker, to write: `gh api -X POST`, `kubectl set image`.
- A connection reaches what its login reaches: a gh login any repository it can, an az login any
  subscription. What a command prints is the worker's: a login that can read Kubernetes Secrets
  or Key Vault hands them over.
- Watch scripts and the Doctor run on your machine, as you, with every connection's login: they are
  text you approved, and run no model.

## What it is made of

| Part | Where it runs | What it does |
|---|---|---|
| core | Docker | The API, the workflows, the read-only page. |
| postgres | Docker | The record, the workflows, the reviews and the index of the knowledge. |
| `knowledge/` | the town folder | The knowledge: Markdown files in git. The core is its one writer; you may edit it by hand. |
| workers runner | Docker | The Mayor's turns and worker steps. Has no connection; sees only `.pw/work`. |
| local runner | your machine | Brokered commands, watch scripts and the Doctor, through the connections it holds. No model. |
| remote runner | any machine, optional | Brokered commands of the connections it holds, over https with its own credential; no database, no worker's files. [`docs/design/rings.md`](docs/design/rings.md) |
| `/pw` skill | your Claude Code session | The front desk: setup, status, questions, approvals on your word. |

## Install

You need Docker, git and [Claude Code](https://docs.claude.com/en/docs/claude-code). No sudo.

In a Claude Code session, say:

```
Install pw-town from https://github.com/asitha-w/pw-town and set up a town for me.
```

Claude reads [`INSTALL.md`](INSTALL.md), builds `pw` and the town's image, installs the `/pw` skill
and walks you through the town: which folder, which of your logins it may have, each as a read-only
connection you say yes to. You type one thing yourself, the Claude token. From then on `/pw` is the
town's front desk in any session.

`INSTALL.md` also has the same steps by hand, and how to update.

## Using it

You talk to the town through your session. These are the commands the skill runs for you; each
takes `--help`.

| To | Commands |
|---|---|
| every day | `now` (`--line`: one line), `inbox`, `reply`, `ask`, `show`, `say`, `again`, `end`, `stop`, `start`, `know` |
| watches, jobs and roles | `define`, `list`, `pause`, `resume`, `fire`, `retire` |
| the town itself | `init`, `up`, `down`, `doctor`, `config get\|set\|validate\|diff\|apply\|add-runner\|restart-runner\|runner-token\|revoke-runner`, `runner join`, `connection add\|login\|check`, `secret claude`, `x`, `clear`, `skill install`, `version` |

Agents and the town's own processes also run `result`, `question`, `core` and `runner`; help does
not list them.

```sh
pw ask "why do pods in shop restart?"     # a Work; prints its id (work-7)
pw ask --citizen "why is web down?"       # the same, run as a citizen
pw show work-7                            # its state and its story so far, in order
pw define crashloops.py                   # try a watch once and ask for your approval (pw reply item-5 approve)
pw now                                    # what needs you, problems, what is running
pw stop                                   # the kill switch: every agent stops now
```

Ids are words and numbers: `work-7` a Work, `item-4` a wait in your inbox, `run-12` a run,
`watch-3` a watch. `pw reply item-4 yes` answers a wait; `pw show <id>` shows what one names. A mistake
in the town's work is never fixed by hand: `pw again work-7 "what was wrong"`.

The town's page (its link is at the end of `pw now`) is read-only and bound to `127.0.0.1`. Its Documentation tab is the
manual, written against the live town.

## Health

`pw doctor` checks this machine, the town (core, database, runners, queues, watches, spend, disk)
and every connection: that it logs in and reaches its system. It also runs by itself when the town
starts, every hour, and before a watch ticks for the connections that watch names in its header.

A connection can carry a repair command, for what is safe to run unattended:

```sh
pw config set connections.grafana.repair "sh ~/bin/grafana-port-forward.sh"
pw config apply
```

When the check fails, the Doctor runs the repair once and checks again. A connection that is still
unreachable is one problem named by the connection, and the watches that need it wait for it
instead of failing. Every run is kept as a health report on the page's Health tab.

## Developing

```sh
make check        # vet, tests (on the development Postgres, started if needed), dependency rules, size guard
make build image  # bin/pw and the town's image
```

`CLAUDE.md` has the rules for a coding agent working in this repository. The schema is
`internal/store/migrations/`; tests never call a real model (`test/fakeclaude`).

## License

MIT. See `LICENSE`.
