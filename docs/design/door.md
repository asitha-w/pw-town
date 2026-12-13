# The door

An agent that thinks holds no login that can write; one broker performs every outside action, in
the place that holds the grant, and records it. This page says how `pw` does that, and what it
still does not stop.

## Three rings

| Ring | Runs | Holds | Never holds |
|---|---|---|---|
| core (Docker) | the API, the workflows, the record | the database, the hashes of the session and runner tokens | any connection's login |
| workers runner (Docker) | the Mayor's turns and every worker step, as uid `agent` | the Claude token, the run's own token, the run's work folder | any connection's login, the session token, the overseer's files |
| local runner (your machine) | brokered commands, watch scripts, the Doctor. No model. | the connections' logins (`.pw/secrets/connection/`) | — |

A local runner serves `watches` and `calls`; it may not serve an agents queue. A worker step goes
to an agents queue, so to a container.

## A brokered command, end to end

1. A worker runs `pw x --connection <name> [--reason …] [--timeout 60s] <tool> <args…>`. `pw`
   sends the argv, the reason and its folder (relative to its work folder) to the core,
   `POST /v1/calls`, with the run's token.
2. The core starts the `call` workflow (queue `core`; its id is the call id, which the core
   chooses), then waits for it up to 80 s.
3. `call`, step `check` (reads town.yaml, so a replay gets the same decision), in this order:
   1. the kill switch: a run's call is refused while the town is stopped; a session's while it is
      stopped with `--all`;
   2. the connection: it exists, and a run's step holds it (`uses`, from the run's DBOS
      attributes, never from the request). With no `--connection`, the one connection of the step
      whose tool runs the first word;
   3. the first word: exactly the connection's tool (`kubectl`, `az`, `gh`, `gcx`), or `git` for a
      gh connection. No path, no shell: the argv goes to `exec` as it is;
   4. `git` (gh connections only) carries `clone`, `fetch`, `push` and `ls-remote`, with the
      subcommand first, no option that runs a program or names a config (`-c`, `--upload-pack`,
      `--receive-pack`, `--exec`, `--template`, `--config`, `--separate-git-dir`, `--reference`,
      `--shared`, `--recurse-submodules`), and every URL `https://github.com/…`. A commit, a branch
      and a merge are local work: the worker does them with git in its container;
   5. the connection's never list, matched on the argv: the entry's program is the first word and
      its other words follow in order; an entry with `@<context>` stands for its connection's
      context.
4. Step `record`: one call record (kind `call`) with the argv, the reason and the agreement in
   force, label `state` `running`, or `refused` with the rule. A refused call ends here.
5. The core enqueues the `command` workflow on queue `calls`; a local runner takes it. Its one
   step:
   1. leaves a marker in `.pw/state/calls/`; finding its own marker means a runner died while
      the command ran: it does not run it again and reports it lost;
   2. the folder: a run's is `.pw/work/<run>/<folder>`, and must resolve (links followed) inside
      `.pw/work/<run>`. A session's call runs in a temporary folder;
   3. the files: any argument (or the part after `=` or a leading `@`) that names an existing
      file or folder must resolve inside the run's work folder; one starting with `~` is refused;
   4. a git repository the command runs in must have a real `.git` inside the work folder, no
      `objects/info/alternates`, and only plain config keys (`core.*` format keys, `remote.*`,
      `branch.*`, `user.*`), every remote `https://github.com/…`;
   5. runs the argv with that connection's login only (never the others'), the context appended
      for kubectl and gcx, and git with `core.hooksPath=/dev/null`, `protocol.allow=never` but
      https, no system or global config, `GIT_CEILING_DIRECTORIES` at the work folder; output is
      capped; the timeout is at most 10 minutes; then opens the work folder back to the agent
      (everything group and world writable, through `os.Root`, which never follows a link out).
6. Step `complete`: the record gets the exit code, stdout and stderr, label `state` `done`
   (`refused` when step 5 refused it, `lost` when no runner finished it).
7. `pw x` prints the output and exits with the command's code: 4 refused, 5 still running after
   80 s (`pw x --wait <call>` picks it up, again for at most 80 s), 1 lost.

The core records; the agent never does. `POST /v1/calls/record` is gone: no token can write a
call record. A queued call outlives a runner restart and runs when a local runner is back; one a
runner was running when it died is recorded `lost`, never run twice. `pw stop` cancels the calls
still queued.

## The workspace

The workers runner mounts one folder of the town, `.pw/work` (at `/town-rw/work`), and no other
of the overseer's. Each worker step gets `.pw/work/<run>`, writable by the agent, its current
folder and `PW_WORK`; it is removed when the step ends. Nothing in it holds a secret: logins stay
in `.pw/secrets`, and git takes the gh login from a credential helper set in the broker's
environment, never written to the repository. The worker clones through the broker
(`pw x … git clone https://github.com/o/r`), reads and edits with its own tools, commits with
`git` in the container, and pushes through the broker (`pw x … git push origin <branch>`). A file
it writes (a pull request body) is read by the brokered command at the same relative path:
`pw x … gh pr create --body-file body.md`. Overseer checkouts are no longer read: a worker clones.

## Identity

The town acts under its own identity. Workers are told that what they open says it was opened by
the town's agent; nothing they read gives them authority (one sentence, `plan.Authority`, in every
worker prompt).

## Removed

The host worker: a worker step on the local runner with the overseer's shell, every login in its
environment and a hook that word-matched Bash (`ShellEnv` in a step, `PW_NEVER`, `GuardShell`, the
string `Breaks`, the hook's call records), `POST /v1/calls/record` and `client.RanCommand`, and
`pw x` running a command itself on the overseer's machine.

## What the door does not stop

- A login that can write can be asked, through the broker, to write a command no never list
  names: `gh api -X POST`, `kubectl set image`. The never list matches words, and a connection's
  `never:` can still be configured away. Earned levels are the next step.
- A connection reaches what its login reaches: `gh` any repository the login can, `az` any
  subscription. `uses` picks the login; the login's scope is the limit.
- The worker shares its folder with the broker while the command runs: it could swap a checked
  file for a link between the check and the tool's open. Commands that read files read them in
  that window only.
- What the worker legitimately read can leave through the container's network (it has one: Claude
  needs it), and the container holds the Claude token in the agent's environment.
- Brokered git and gh run on the host in a repository the worker wrote. Its config is held to an
  allow-list of keys and hooks are off, but any other file of a repository that a future git
  release reads a program from would pass: watch git upgrades.
- The overseer's own `pw x` goes through the broker but skips the workspace checks (no run folder).
- Watch scripts and the Doctor still run on the host with the logins in their environment: they are
  text the overseer approved, and run no model.
- A command already running when `pw stop` comes finishes, within its timeout.
