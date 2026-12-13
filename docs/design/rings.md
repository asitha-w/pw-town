# The rings

A runner that dials out to the town with its own credential and carries calls for the connections
whose logins it holds. This page says which ring holds what, how `pw` places a call on a runner
that reaches the core over its API instead of over the database, and what that still does not do.
The town has no identity of its own yet: a runner carries the logins the operator lends.

## The rings and what each holds

| Ring | Where | Reaches the core by | Holds | Never holds |
|---|---|---|---|---|
| core | Docker, beside Postgres | — | the database, DBOS, the hashes of every token and credential | any connection's login |
| workers runner (the Mayor and every worker, as uid `agent`, one run at a time per container) | Docker | the database (agent steps) | the Claude token, the runner token, the DBOS database password, a run's token, `.pw/work` | any connection's login, the session token, the overseer's other files |
| local runner (brokered commands, watch scripts, the Doctor; no model) | the overseer's machine | the API (calls) and the database (watch scripts) | the logins of the connections it holds (`.pw/secrets/connection/`), its runner credential | — |
| remote runner | any machine | the API only, HTTPS | the logins of the connections it holds, its runner credential | the database address and password, DBOS, the session token, `.pw/work` |

A runner in `town.yaml` is `where: docker`, `local` or `remote`. Only a docker runner serves an
agents queue (`agents`, `agents:<class>`), and it may not serve `calls`; a local runner serves
`watches` and `calls`; a remote runner serves `calls` only (`town.Config.Validate`). Every connection
names the runner that holds its login: `runner: <name>` (default: the town's first local runner),
which must be a local or remote runner that serves `calls`. It is part of the connection's agreement
on record ([`door.md`](door.md#the-agreement-on-record)): moving a login to another runner revokes
the row and makes a new one.

## A call, end to end

1. A worker's `pw x` reaches the core; the `call` workflow checks and records it
   ([`door.md`](door.md)) and enqueues `command` on queue `calls`.
2. **The core serves `calls` itself.** Its `command` workflow stands in for the runner. Step
   `hand` writes one row of `town.handoffs` (id = the command's workflow id, the runner that holds
   the connection, the argv, the folder, the timeout, `claim_by` and `due`). Then it waits, durably
   (`dbos.Recv`, topic `carried`), until `due`.
3. The runner long-polls `POST /v1/runners/self/claim` (at most 20 s a request, so it passes an
   ordinary reverse proxy). The claim is one `update … where state = 'queued' and runner = <its
   name> and claim_by > now() … for update skip locked`: a hand-off goes to one runner, once.
4. The runner leaves its marker (`.pw/state/calls/<id>` in its folder), runs the command with the
   door's checks (`runner.Local`: that connection's login only, no shell; [`door.md`](door.md)),
   and posts the outcome to `POST /v1/runners/self/handoffs/{id}` until the core takes it.
5. The core writes the outcome into the row only if it is still `claimed` by that runner, then wakes
   the `command` workflow. Step `settle` reads the row; a row still queued or claimed is made `lost`
   in the same statement, so a late result can never land after it.
6. `call` completes the record, with label `runner`: who carried it.

| Case | What happens |
|---|---|
| runner away | the hand-off waits in `queued` until `claim_by` (90% of `CallQueued`), then is lost; the record and `pw x` say which runner it waits for and when it was last seen |
| runner dies mid-work | its marker survives: at its next start it reports the call `lost`. A runner that never comes back: the row is lost at `due`. Never run twice |
| core restarts | `command` is recovered at `Recv`; the runner keeps posting its outcome until the core takes it; a wake sent while the workflow was down is kept by DBOS |
| credential revoked | every request with it is 401; its `claimed` hand-offs are made `lost` and their workflows woken. A runner that joins again loses its `claimed` hand-offs the same way |
| claimed twice | impossible: the claim is one guarded update. A result posted twice is taken once |

## Tokens and what each may call

| Token | Issued by | Kept | May call |
|---|---|---|---|
| session | `pw init` | `.pw/secrets/tokens/session` | everything a person does |
| registration token (`pwi_`) | the session: `pw config runner-token <name>` | shown once; its hash, 1 hour, single use | `POST /v1/runners/join`, once |
| runner credential (`pwc_`) | the core, at join | the runner's machine, `.pw/secrets/runners/<name>`; its hash in `town.runners` | `/v1/whoami`, its heartbeat, `GET /v1/runners/self` (what it holds), and `/v1/runners/self/…`: claim hand-offs of the connections it holds, post their outcome |
| runner token (`pwr_`) | `pw init` | `.pw/secrets/tokens/runner`, mounted in docker runners | the database transport's routes: claim a run's token (once per attempt, naming the executor DBOS gave the run), progress, usage, transcript, the Doctor's report; heartbeat only as a local or docker runner of town.yaml |

A runner credential cannot read the record, the inbox, knowledge or the page's data, cannot start
a call, cannot claim another runner's hand-off, and cannot act as the session: the guard refuses it
on every route outside its own. The local runner gets its credential through the same exchange,
done by itself at start with the session token; a revoked one is not replaced. `pw list runner` shows each runner, `pw config revoke-runner <name>` revokes
one.

## The work folder

A worker's folder is one folder on the machine of the workers runner. The rule: **a call runs in
the agent's work folder only on a local runner; a remote runner carries every call in an empty
folder of its own, deleted after it, and no file travels with a call.** The door's file checks
(`town.Workspace`) run against that empty folder, so an argument naming a file on the remote
machine is refused. So brokered `git clone`/`push`, `gh pr create --body-file` and
`kubectl apply -f` need a connection held by the local runner; reads, `gh api`, `gh pr comment
--body` and `kubectl rollout restart` work anywhere. A worker is told in its brief which of its
connections are held on another machine and cannot see its files. Files that travel with the call
are not built (below).

Every agent run is uid `agent`, which could read another run's token in `/proc`, so a docker
runner runs one at a time, whatever queues it serves; `count:` instances give runs side by side,
each in a container (its own processes) of its own. Before and after each run everything of uid
`agent` is killed and its temporary files removed. A run's folder (`/var/lib/pw/runs`) and a
worker's work folder are made new for the run, under a 0711 parent, named by the run and a digest
of its token (`town.RunFolder`); one found there already fails the step. The work folders of all
instances share `.pw/work`: another instance's run reaches one only by its name, and a name is a
secret only as far as no command line shows it, so this is not a boundary. One container per run
is the plan ([`../../SECURITY.md`](../../SECURITY.md#workers)).

## What must be exposed

The core does not terminate TLS. To reach it from another machine, put the operator's own reverse
proxy or tunnel in front of the core's port and expose **only** `POST /v1/runners/join`,
`POST /v1/runners/heartbeat`, `GET /v1/whoami`, `GET /v1/runners/self` (no trailing slash: a
runner reads it at start) and `/v1/runners/self/*`. Never the page, any
other `/v1/` route, or Postgres. A runner refuses a town URL that is plain HTTP unless its host is
`localhost`, `127.0.0.1` or `::1`.

## One kind of runner, or two

Calls travel over the API for every runner, the local one included: one path for the thing that
holds a login, one claim, one marker. Agent steps and watch scripts still travel over the database
(DBOS queues): moving them would need the same hand-off for `agent` (whose workflow also takes the
Mayor's outcome by `Recv`, and whose queues' concurrency is per executor) and for `script` (which
runs with the login of every connection its runner holds), and a credential per docker runner in
place of the shared runner token. That is not built; until it is, runners other than a remote one
open the database.

## What this does not do yet

- Agent steps and watch scripts on a remote runner (a ring that thinks elsewhere, or watches with
  logins that are not on the overseer's machine). The Doctor does not check the login of a
  connection a remote runner holds: it says so ("its login is not checked here"); when the runner was
  last seen shows in `pw list runner`.
- Files with a call. A remote ring that also thinks would carry its own work folder.
- A call that waits longer than `CallQueued` (2 minutes) for its runner: a laptop asleep for an
  hour loses the calls asked of it meanwhile, on the record, and the worker is told.
- TLS in the core, and any limit on how often a registration token may be tried (it is 192 random
  bits).
