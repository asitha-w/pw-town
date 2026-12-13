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

Workers no longer read your checkouts: a worker clones what it needs into its own work folder. If
the town's `environment` points workers at folders on your machine, say instead which repositories
to clone.

## Moving knowledge to a new town

A town's knowledge (its types, nodes, entries and edges) moves as one file. From a running town:

```sh
pw know dump knowledge.sql        # in the old town's folder
pw know load knowledge.sql        # in the new town's folder
```

From an older town's database, whose core is down or has no `pw know dump`, the file is pg_dump's
own: the knowledge schema has not changed, and `pw know load` reads pg_dump's COPY blocks.

```sh
pg_dump --data-only --schema=knowledge "$OLD_DATABASE_URL" > knowledge.sql
```

The load is one transaction. It adds the types the new town lacks, every node, the entries whose
idempotency key the town has not stored, and the edges. A node the new town already has stops the
load before anything is written; `pw know load --replace knowledge.sql` overwrites it. Embeddings
are not carried: a loaded node has none, and `pw know find` finds it by its words.
