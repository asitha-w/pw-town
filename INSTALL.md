# Installing pw-town

This file is written for Claude Code. A person asks their session to install pw-town; the session
reads this and does it. Every step is also a command a person can run by hand.

## What you need

- Linux or macOS.
- Docker, running. If it is missing, stop and tell the person how to install it for their OS; never
  install it for them and never use `sudo`.
- git.
- Claude Code, which is where you are.

## Steps

1. Get the source and build `pw` and the town's image. It installs into `~/.local/bin`, needs no
   sudo, and changes nothing when run a second time.

   ```sh
   git clone https://github.com/asitha-w/pw-town ~/.cache/pw-town/src
   PW_FROM_SOURCE=1 PW_SRC=~/.cache/pw-town/src sh ~/.cache/pw-town/src/install.sh
   ```

   If the installer says `~/.local/bin` is not on the PATH, give the person the line it prints.

2. Install the front desk skill, so `/pw` works in any folder:

   ```sh
   pw skill install
   ```

3. Follow the skill. `~/.claude/skills/pw/SKILL.md` now holds the rest: it runs `pw doctor`, asks
   which folder is the town and what to call it, shows the logins it found, and starts the town.
   Read it and carry on from its "not in a town" section. In a new session the person types `/pw`.

## What stays with the person

- **Each login the town gets.** Show what `pw init` found, say that each would be read-only, and add
  only the ones the person says yes to.
- **The Claude token.** It is typed, never passed through you: the person runs `! pw secret claude`
  and pastes the token from `claude setup-token`.
- **Logins that open a browser.** The person runs `! pw connection login gh` or
  `! pw connection login az` themselves.

## By hand

```sh
mkdir ~/my-town && cd ~/my-town
pw init --name my-town
pw connection add kube --context <a kubectl context>
pw secret claude          # paste the token from: claude setup-token
pw up                     # prints the address of the town's page
pw doctor
```

## Updating

Get the new source and build it, then `pw up` in the town folder:

```sh
git -C ~/.cache/pw-town/src pull --ff-only
PW_FROM_SOURCE=1 PW_SRC=~/.cache/pw-town/src sh ~/.cache/pw-town/src/install.sh
```

A town keeps its token, its connections and its data through every update.

A town made before the broker (its local runner serves `agents`) is refused until its runners
move: workers now think in the docker runner, and the local runner serves brokered commands.

```sh
pw config set runners.local.serves "[watches, calls]"
pw config set runners.workers.serves "[agents:staff, agents]"
pw config apply
```

A town made before earned levels needs its data moved, with its Postgres up and before the new
core starts:

```sh
sh scripts/move-levels.sh <town folder>           # what would change
sh scripts/move-levels.sh <town folder> --apply
```

It adds the connections' `changes` and `reads`, unmarks every reviewed playbook (review each again:
`pw know set playbook/<slug> reviewed=true`) and drops `autonomy` from town.yaml. Every connection
is then read only: give each that may change something its ceiling, `pw config set
connections.<name>.changes propose` (or `finish`), and `pw config apply`.

A town made before following through needs one table, with its Postgres up and before the new
core starts:

```sh
sh scripts/move-follow.sh <town folder>           # what would change
sh scripts/move-follow.sh <town folder> --apply
```

It makes `town.settled` and lists the playbooks that counted a change nobody verified as good:
from now on only a verified change counts, so such a playbook may fall back from finish to
propose. town.yaml needs nothing: `follow:` (`every` 10m, `tell_after` 24h, `came_back` 7d) has
defaults. Works already running keep their old path; a done wait nobody answers now ends them
unanswered.

A town made before a kube connection could be held to namespaces needs one column, with its
Postgres up and before the new core starts:

```sh
sh scripts/move-namespaces.sh <town folder>           # what would change
sh scripts/move-namespaces.sh <town folder> --apply
```

Every connection stays unheld until you name its namespaces: `pw config set
connections.<name>.namespaces "[<namespace>]"`, then `pw config apply`.

A town made before runners carried calls over the API needs one column and two tables, with its
Postgres up and before the new core starts:

```sh
sh scripts/move-rings.sh <town folder>           # what would change
sh scripts/move-rings.sh <town folder> --apply
```

Every connection is held by the town's local runner, as before, so no agreement changes. A
brokered command the old local runner had taken and not finished is recorded lost when its wait
ends, never run again (the dry run counts them; `pw stop` first, and let running calls end, to have
none). At its first start the local runner gets its own credential
(`.pw/secrets/runners/<name>`), the same way a runner on another machine does. town.yaml needs
nothing.

Workers no longer read your checkouts: a worker clones what it needs into its own work folder. If
the town's `environment` points workers at folders on your machine, say instead which repositories
to clone.

## A runner on another machine

A remote runner carries the calls of the connections it holds, from any machine, and never opens
the town's database: it dials out to the core over https with a credential of its own
([`docs/design/rings.md`](docs/design/rings.md)). Use it for logins that are the town's own and
should stay reachable while your machine sleeps (the town's follow-through reads), or for a system
only that machine reaches. It carries no agent steps and no watch scripts, and it does not see the
workers' files: a command that reads a file a worker wrote (`git push`, `gh pr create
--body-file`, `kubectl apply -f`) needs a connection held by the local runner.

1. **Reach the core over https.** The core listens on `127.0.0.1` only and does not terminate TLS.
   Put your own reverse proxy or tunnel in front of its port (`ports.core` in town.yaml) and
   expose only these paths: `POST /v1/runners/join`, `POST /v1/runners/heartbeat`, `GET
   /v1/whoami`, `GET /v1/runners/self` and everything under `/v1/runners/self/`. Never the page (`/`), any other `/v1/`
   route, or Postgres. A claim holds its request up to 20 seconds; any proxy timeout above that
   works. A runner refuses a plain `http://` URL unless it is this machine.
2. **Add the runner** in the town folder, give it the connection, and apply:

   ```sh
   pw config add-runner ops --where remote --serves calls
   pw config set connections.prod "{tool: kubectl, context: prod-ro, runner: ops}"
   pw config apply
   pw config runner-token ops        # shown once; one use; one hour
   ```

3. **On the other machine**, with `pw` and the connection's tool installed, in an empty folder:

   ```sh
   pw runner join --url https://town.example.org --token pwi_…
   pw connection add kube --context prod-ro --name prod   # or: pw connection login az|gh --name <name>
   pw runner --dir .
   ```

   Keep `pw runner --dir <folder>` running (a systemd user unit or a launchd agent, as `pw up`
   makes for the local runner). The folder holds the town's URL, the runner's credential and the
   logins it holds, mode 600; nothing of the town's database.
4. `pw list runner` shows each runner, where it is, what it holds and when it was last seen; a
   call for a runner that is away waits up to two minutes, then is recorded lost, and `pw now`
   names the runner. `pw config revoke-runner ops` stops its credential at once; the calls it had
   claimed are recorded lost. A new `pw config runner-token ops` admits it again.

To move a connection's login from your machine to a remote runner, set its `runner:` and log it
in on that machine; the connection's agreement is recorded again under a new id.

## Moving knowledge to a new town

A town's knowledge is the folder `knowledge/` in the town folder, a git repository; Postgres holds
only an index of it. To give a new town the old one's knowledge, clone the folder into the new
town's folder before its first `pw up`, or with its core stopped, then read it in:

```sh
git clone <old town>/knowledge <new town>/knowledge
pw know rebuild                   # in the new town's folder, once it is up
```

The reviews of playbooks are not in the files (only your session gives one): review each again in
the new town, `pw know set playbook/<slug> reviewed=true`.

A town made before knowledge was files keeps it in its database only, and its new core refuses to
start until it moves. **Back the town up first**: its Postgres up, its core stopped
(`docker stop pw-<id>-core-1`; the id is in town.yaml):

```sh
docker exec pw-<id>-postgres-1 pg_dump -U postgres pwtown > town-backup.sql
sh scripts/move-knowledge.sh <town folder>            # what would move
sh scripts/move-knowledge.sh <town folder> --apply    # the files, one commit per node
pw up
pw know rebuild                                       # the index, from the files alone
sh scripts/move-knowledge.sh <town folder> --check    # nothing lost: counts before and after
```

`--apply` writes every node, with its entries and links, to `knowledge/<type>/<slug>.md`, carries
each reviewed playbook's review into `knowledge.reviews`, and drops the embedding columns and the
`vector` extension, which nothing read. It keeps a snapshot of every node, entry and link, and
`--check` compares the index rebuilt from the files with it: a line for anything lost, the counts
per type, and only when nothing was lost is the snapshot dropped. A second `--apply` moves nothing.
