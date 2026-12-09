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
