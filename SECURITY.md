# Security

## The trust line

The user of the machine the town runs on is trusted; containers are not. Connections (the town's
logins: a kubeconfig, an az or gh login, a Grafana context) stay with the runner that holds them,
on the host or on a remote runner's machine, and never enter a container. The workers runner in a
container takes the Mayor's turns and has no connection.

## Remote runners

A remote runner ([`docs/design/rings.md`](docs/design/rings.md)) is a machine the overseer trusts
with the logins of the connections it holds, and with nothing else of the town:

- It reaches the core over https only (plain http only to this machine), with a credential of its
  own (`pwc_`), kept on its machine, mode 600. The core keeps only its hash. It is made by
  exchanging a registration token the session issues (`pw config runner-token`: shown once, one
  use, one hour, kept as a hash).
- It holds no database address or password, no DBOS, no session token, no runner token and no
  worker's files: it carries every call in an empty folder of its own.
- Its credential can call `GET /v1/whoami`, its heartbeat, and `/v1/runners/self` and `/v1/runners/self/…`: claim the
  calls handed to it, post their outcome, read the connections it holds. The guard refuses it on
  every other route: the record, the inbox, knowledge, the page's data, any session route, the runner
  token's routes. It cannot claim another runner's call, and it cannot start a call.
- The core does not terminate TLS. Expose only the runner routes above through your own reverse
  proxy or tunnel, never the page, any other `/v1/` route or Postgres.

**A stolen runner credential** lets its holder, until you revoke it (`pw config revoke-runner`):
claim the calls handed to that runner and so see their commands (argv, folder, the connection's
name, tool and context; never a login, since the logins stay on the runner's machine); answer them
with any output and exit code it likes, which the town records as that runner's (a forged answer
can mislead a worker and the record); and keep calls from running, by claiming them and never
answering (each is recorded lost). It cannot run anything with a login it does not have, read the
record or knowledge, start work, or reach another runner's calls. A stolen machine is the same plus
its logins: revoke the runner and the logins themselves.

## The page

The core serves the town's page, read-only, at the address `pw up` and `pw now` print:

- It is bound to `127.0.0.1`. It has no login step, but it has a key: the link `pw up` and `pw now`
  print carries it (`?key=…`), made from the session token's hash, which only the core and your
  session have (never a runner, a container or the database). The page turns it into a cookie
  (HttpOnly, SameSite=Strict) and drops it from the address. A request without the key is not the
  page, whatever Host name it gives: a container on the town's network (the workers runner reaches
  the core at `http://core:8080`) can name `localhost`, and so the Host proves nothing.
- It answers only to this machine's names (`127.0.0.1`, `localhost`, `::1`) by the request's Host
  name, so a site cannot reach it by DNS rebinding. Its data and live updates are refused to a
  browser request from another origin.
- Every request it answers is a GET under a strict Content Security Policy; nothing on it submits, and it cannot
  be framed.

The page shows each agent's prompt, which carries the results of earlier steps. No secret goes into
a prompt by design; as a second line, text shaped like a token is masked where a prompt is shown.

A runner container on the same machine can reach the core, but not read the page: it holds no key.

## Workers

- A worker thinks in a container that holds no connection's login, no session token and none of
  your files. The workers runner's container mounts the Claude token, the work folders
  (`.pw/work`), and also the shared runner token and the DBOS database password, which the agent's
  uid cannot read.
- Every agent run (the Mayor's turns, workers' steps) is the one uid `agent`. A workers container
  runs one at a time, so no other run is beside it to read its token (`/proc/<pid>/environ`; the
  token is never in a command line). Before and after each run, every process of uid `agent` is
  killed and its temporary files removed. Its run folder and work folder are made new under a
  0711 parent and named by a digest of its token; one found there already fails the step.
  `count:` instances run side by side, each its own container, and share `.pw/work`: their runs
  cannot see each other's processes, but a work folder's name is a secret only as far as no
  command line shows it, so folder secrecy is not a boundary between instances.
- **Open: one container per run, and no database role in it.** The workers container holds the
  DBOS password (role `pw_dbos`, the `dbos` schema): a process that took over the runner's uid
  could enqueue a workflow the core never checked or recorded, such as a `command` hand-off, and
  with the shared runner token claim the token of a run it was not given. The core narrows the
  second (a run's token goes once per attempt to the executor DBOS gave the run; after a core
  restart, a run's next claim is its first again) but cannot close it while the token is
  shared. Instances share `.pw/work`. The plan: one container per run,
  started by the core or the local runner, holding only its own work folder and token; runs
  handed over the API as calls are, with a credential per docker runner like a remote runner's
  (`pwc_`); no database role in any container.
- It reaches a system only through the broker (`pw x`): the core checks that its step holds the
  connection, that the first word is the connection's tool (no shell), that the tool's floor allows
  it (nothing that prints a login, sends it elsewhere or runs a program the worker wrote) and that
  the never list does not name the command, and that a change (any command not known to be a
  read) is allowed by the connection's `changes` and the Work's earned level or your leave; it
  records it, and the runner that holds the connection runs it with that connection's login only.
  [`docs/design/levels.md`](docs/design/levels.md) has the levels and what they do not stop.
  [`docs/design/door.md`](docs/design/door.md) has the checks and what they do not stop.
- **Give the town the weakest login that does the job.** A connection is read only by default
  (`changes: none`), but the read list matches words: a login that can write is one wrong entry in
  it, or one `changes` raised, away from writing.
- Only your session marks a playbook reviewed, and any change to its text unmarks it. Leave is given
  only by your yes in the inbox; no reply is no.
- A connection's agreement is a promise kept by a model, not a lock; a never list matches words.
- What a command prints goes to the worker: a login that can read secrets hands them over.
- Every brokered command is recorded by the town, with its output for 14 days; no token can write a
  call record.
- Watch scripts and the Doctor run on your machine with the logins of every connection the local
  runner holds: they are text you approved and run no model.

## Knowledge

The town's knowledge is Markdown files in the town folder's `knowledge/`, a git repository. The core
mounts that folder read-write at `/town-rw/knowledge`, beside `watches/`; no runner mounts it, so a
worker or the Mayor reads knowledge only through the API and never writes a file. The core is the
one writer: each write is a commit by `pw town <town@pw.invalid>` whose message names who wrote it
(your session, a run, a Work, a watch). The folder holds no login, token or command output:

- Text shaped like a token is masked before a write reaches the index or a file, and a hand edit
  that holds one is refused, left as it is and never committed.
- What a command printed stays in the record, in Postgres; a Work's node holds a summary of its
  milestones, not their output. Prose that quotes output is not detected: the masking is a second
  line, as on the page.
- The core runs git with hooks, fsmonitor and signing off and no credential prompt, and never
  pushes or pulls: where the folder goes (a `git remote`, a backup) is yours, and no credential is
  ever put in its `.git/config`.
- You may edit a file by hand; the core checks it against its type and commits it as yours. A
  playbook's review is not in its file: only your session gives it (`pw know set playbook/<slug>
  reviewed=true`), it is held in Postgres for that version of the text, and a file that says
  `reviewed` reviews nothing.

## Reporting a problem

Use GitHub's private vulnerability reporting on this repository: the **Security** tab, then
**Report a vulnerability**. Please do not open a public issue for it.
