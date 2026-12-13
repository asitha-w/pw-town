# The rings

A runner that dials out to the town with a token, always on, under the town's own identity. This
page says how `pw` places a call on a runner that reaches the core over its API instead of over the
database, and what that still does not do.

## The rings and what each holds

| Ring | Where | Reaches the core by | Holds | Never holds |
|---|---|---|---|---|
| core | Docker, beside Postgres | — | the database, DBOS, the hashes of every token and credential | any connection's login |
| workers runner | Docker | the database (agent steps) | the Claude token, a run's token, `.pw/work` | any login, the session token |
| local runner | the overseer's machine | the API (calls) and the database (watch scripts) | the logins of the connections it holds, its runner credential | — |
| remote runner | any machine | the API only, HTTPS | the logins of the connections it holds, its runner credential | the database address and password, DBOS, the session token, `.pw/work` |

A runner in `town.yaml` is `where: docker`, `local` or `remote`. A remote runner serves `calls`
only. Every connection names the runner that holds its login: `runner: <name>` (default: the town's
local runner). It is part of the connection's agreement on record (`town.connections.runner`):
moving a login to another runner revokes the row and makes a new one.

## A call, end to end

1. A worker's `pw x` reaches the core; the `call` workflow checks and records it as before
   ([`door.md`](door.md)) and enqueues `command` on queue `calls`. That step sequence is unchanged.
2. **The core serves `calls` itself.** Its `command` workflow stands in for the runner. Step
   `hand` writes one row of `town.handoffs` (id = the command's workflow id, the runner that holds
   the connection, the argv, the folder, the timeout, `claim_by` and `due`). Then it waits, durably
   (`dbos.Recv`, topic `carried`), until `due`.
3. The runner long-polls `POST /v1/runners/self/claim` (at most 20 s a request, so it passes an
   ordinary reverse proxy). The claim is one `update … where state = 'queued' and runner = <its
   name> and claim_by > now() … for update skip locked`: a hand-off goes to one runner, once.
4. The runner leaves its marker (`.pw/state/calls/<id>`, as before), runs the command exactly as
   the local runner did (`runner.Local`: that connection's login only, no shell), and posts the
   outcome to `POST /v1/runners/self/handoffs/{id}` until the core takes it.
5. The core writes the outcome into the row only if it is still `claimed` by that runner, then wakes
   the `command` workflow. Step `settle` reads the row; a row still queued or claimed is made `lost`
   in the same statement, so a late result can never land after it.
6. `call` completes the record as before, now with label `runner`: who carried it.

| Case | What happens |
|---|---|
| runner away | the hand-off waits in `queued` until `claim_by` (90% of `CallQueued`), then is lost; the record and `pw x` say which runner it waits for and when it was last seen |
| runner dies mid-work | its marker survives: at its next start it reports the call `lost`. A runner that never comes back: the row is lost at `due`. Never run twice |
| core restarts | `command` is recovered at `Recv`; the runner keeps posting its outcome until the core takes it; a wake sent while the workflow was down is kept by DBOS |
| credential revoked | every request with it is 401; its `claimed` hand-offs are made `lost` and their workflows woken |
| claimed twice | impossible: the claim is one guarded update. A result posted twice is taken once |

## Tokens and what each may call

| Token | Issued by | Kept | May call |
|---|---|---|---|
| session | `pw init` | `.pw/secrets/tokens/session` | everything a person does |
| registration token (`pwi_`) | the session: `pw config runner-token <name>` | shown once; its hash, 1 hour, single use | `POST /v1/runners/join`, once |
| runner credential (`pwc_`) | the core, at join | the runner's machine, `.pw/secrets/runners/<name>`; its hash in `town.runners` | `/v1/whoami`, its heartbeat, and `/v1/runners/self/…`: claim hand-offs of the connections it holds, post their outcome, read what it holds |
| runner token (`pwr_`) | `pw init` | `.pw/secrets/tokens/runner`, mounted in docker runners | the database transport's routes: claim a run's token, progress, usage, transcript, the Doctor's report |

A runner credential cannot read the record, the inbox, knowledge or the page's data, cannot start
a call, cannot claim another runner's hand-off, and cannot act as the session: the guard refuses it
on every route outside its own. The local runner gets its credential through the same exchange,
done by `pw` for it. `pw list runner` shows each runner, `pw config revoke-runner <name>` revokes
one.

## The work folder

A worker's folder is one folder on the machine of the workers runner. The rule: **a call runs in
the agent's work folder only on a local runner; a remote runner carries every call in an empty
folder of its own, deleted after it, and no file travels with a call.** The door's file checks
(`town.Workspace`) run against that empty folder, so an argument naming a file on the remote
machine is refused as before. So brokered `git clone`/`push`, `gh pr create --body-file` and
`kubectl apply -f` need a connection held by the local runner; reads, `gh api`, `gh pr comment
--body` and `kubectl rollout restart` work anywhere. A worker is told in its brief which of its
connections are held on another machine and cannot see its files. Files that travel with the call
are the next step's choice, not a half-safe transfer here.

## What must be exposed

The core does not terminate TLS. To reach it from another machine, put the operator's own reverse
proxy or tunnel in front of the core's port and expose **only** `POST /v1/runners/join`,
`POST /v1/runners/heartbeat`, `GET /v1/whoami` and `/v1/runners/self/*`. Never the page, any
other `/v1/` route, or Postgres. A runner refuses a town URL that is plain HTTP unless its host is
`localhost`, `127.0.0.1` or `::1`.

## One kind of runner, or two

Calls travel over the API for every runner, the local one included: one path for the thing that
holds a login, one claim, one marker. Agent steps and watch scripts stay on the database for this
step: moving them needs the same hand-off for `agent` (whose workflow also takes the Mayor's
outcome by `Recv`, and whose queues' concurrency is per executor) and for `script` (which runs with
every connection's login), and a credential per docker runner in place of the shared runner token.
That is the next step, and when it lands only the core opens the database and the runner token
goes. Until then the difference is what travels: calls over the API, steps and watch scripts over
the database.

## What this does not do yet

- Agent steps and watch scripts on a remote runner (a ring that thinks elsewhere, or watches with
  logins that are not on the overseer's machine). The Doctor checks only the connections its own
  runner holds; one held elsewhere shows its runner's last heartbeat, not a login check.
- Files with a call. A remote ring that also thinks would carry its own work folder.
- A call that waits longer than `CallQueued` (2 minutes) for its runner: a laptop asleep for an
  hour loses the calls asked of it meanwhile, on the record, and the worker is told.
- TLS in the core, and any limit on how often a registration token may be tried (it is 192 random
  bits).
