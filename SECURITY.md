# Security

## The trust line

The user of the machine the town runs on is trusted; containers are not. Connections (the town's
logins: a kubeconfig, an az or gh login, a Grafana context) stay on the host and never enter a
container. The workers runner in a container takes the Mayor's turns and has no connection.

## The page

The core serves the town's page, read-only, at the address `pw up` and `pw now` print:

- It is bound to `127.0.0.1`, and has no login.
- It answers only to this machine's names (`127.0.0.1`, `localhost`, `::1`) by the request's Host
  name, so a site cannot reach it by DNS rebinding. Its data and live updates are refused to a
  browser request from another origin.
- Every request it answers is a GET under a strict Content Security Policy; nothing on it submits, and it cannot
  be framed.

The page shows each agent's prompt, which carries the results of earlier steps. No secret goes into
a prompt by design; as a second line, text shaped like a token is masked where a prompt is shown.

A runner container on the same machine can reach the core and read the page. That is accepted.

## Workers

- A worker thinks in a container that holds no login, no session token and none of your files: only
  its run's token, the Claude token and its own work folder (`.pw/work/<run>`).
- It reaches a system only through the broker (`pw x`): the core checks that its step holds the
  connection, that the first word is the connection's tool (no shell), that the tool's floor allows
  it (nothing that prints a login, sends it elsewhere or runs a program the worker wrote) and that
  the never list does not name the command, and that a change (any command not known to be a
  read) is allowed by the connection's `changes` and the Work's earned level or your leave; it
  records it, and the local runner runs it with that connection's login only.
  [`docs/design/levels.md`](docs/design/levels.md) has the levels and what they do not stop.
  [`docs/design/door.md`](docs/design/door.md) has the checks and what they do not stop.
- **Give the town the weakest login that does the job.** A connection is read only by default
  (`changes: none`), but the read list matches words: a login that can write is one wrong entry in
  it, or one `changes` raised, away from writing.
- Only your session marks a playbook reviewed, and any change to its text unmarks it. Leave is given
  only by your yes in the inbox; no reply is no.
- A connection's agreement is a promise kept by a model, not a lock; a never list matches words.
- What a command prints goes to the worker: a login that can read secrets hands them over.
- Every brokered command is recorded by the town, with its output; no token can write a call record.
- Watch scripts and the Doctor run on your machine with every connection's login: they are text you
  approved and run no model.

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
