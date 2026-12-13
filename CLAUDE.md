# Platform Watch (`pw`)

A small town of agents that does platform legwork for one engineer, built in Go on Postgres and
DBOS. `README.md` says what it is; `docs/README.md` indexes the rest (how it reaches a user's
systems is `docs/design/door.md` and `docs/design/rings.md`). Read both first.

## Where things are

| Path | What |
|---|---|
| `cmd/pw` | The one binary: the CLI, and `pw core` and `pw runner`, the town's own processes. |
| `internal/api` | The core's HTTP API and the Town Hall snapshot. `internal/api/client` is what everything else holds. |
| `internal/flow` | The DBOS workflows: Works, watch runs, schedules, waiting for a person. |
| `internal/runner` | A runner: agent steps, watch scripts, and the Doctor's rounds on a local one. |
| `internal/doctor` | The health check: this machine, the town, each connection. |
| `internal/town` | The town folder: `town.yaml`, init, apply, the problem catalogue. |
| `internal/plan`, `internal/watch`, `internal/know` | The plan language, watch scripts and their output, Town knowledge. |
| `internal/guard` | The hook of an agent run: what a Mayor may run, and the never lists. |
| `internal/store/migrations` | The schema. `0001_town.sql` is the town; `0002_knowledge.sql` is Town knowledge. |
| `assets` | What ships inside the binary: skills, built-in roles and watches, the image's Dockerfile. |

## Rules that always hold

- The trust line: this machine's user is trusted; containers are not. Connections (the town's
  logins) stay with the runner that holds them, on the host or on a remote runner's machine that
  the overseer chose, and never enter a container. A remote runner is trusted with the logins it
  holds and nothing else: no database, no session, no worker's files; its credential only claims
  and answers its own calls (`docs/design/rings.md`, `SECURITY.md`). Anything that moves that line,
  or widens what a connection or a runner credential may do without asking, needs the overseer.
  Ask; do not decide.
- One word for one thing. A connection is a connection in the CLI, the config, the schema, the
  page and the comments. Do not add a second name, and do not keep an old one for compatibility.
- The schema is one clean file per schema. Change a table in place and move a town's data with a
  one-off script; do not stack migrations that undo each other.
- Never `sudo`, never install Docker; give the user a `! <command>` to run.
- Never put secrets in commits, logs, fixtures or DBOS workflow inputs.
- Nothing about one user's environment (cluster names, hosts, organisations) goes into the
  repository: examples use neutral names.
- Tests never call real Claude; use `test/fakeclaude`.
- `make check` must pass before a change is done (vet, tests on Postgres, dependency rules, size guard on
  lines of Go without tests).
- `flow.VersionTown` never changes: a workflow whose steps change shape takes the new path behind
  `dbos.Patch`, so a run recorded before the change replays the old one.
- Nothing waits for a person except through `flow.WaitForPerson`; nothing a worker can run
  blocks longer than 90 s.
- Give the Linux equivalent of anything Mac-specific.
- Comments say what the code does and why, for a reader who was not there. No ticket or task ids.
