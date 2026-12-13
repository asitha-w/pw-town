# pw-town

Platform Watch (`pw`) is an agent meant to be a responsible member of a platform team. It is not a
loose crowd of agents that leaves pull requests for a person to finish. It watches your systems,
finds out why something is wrong, acts within what it has earned, and follows its work through
until the fix is verified on the live system.

It runs as a small, self-hosted town of agents for one engineer. You talk to it from your own
Claude Code session, and you decide.

Product page: https://asitha-w.github.io/pw-town/

## The constitution

Full text, and what is built so far: [`CONSTITUTION.md`](CONSTITUTION.md). Not all of it is built yet.

- **The premise.** This town works on live systems, with authority that belongs to someone else: a
  mistake costs an outage, and the operator answers for it.
- **1. Delegated authority.** The town acts under its own identity, on authority the operator
  lends it. *Which grant covers this action?*
- **2. Earned confidence.** Inside what is delegated, the town starts by asking and moves to acting
  on its own record, per kind of job. *What evidence let the town do this without asking?*
- **3. Accountable.** Before anything leaves the town, it is validated against the live system and
  the way back is known. *Could the operator defend this action to their team from the record
  alone?*
- **4. Owns the outcome.** Done means live, verified and the alert cleared, not a pull request.
  *If the operator were away for a week, would this be finished or abandoned?*

## How it works

```
  watch scripts ── finding ──▶ a Work ──▶ agents think, holding no login
  (no model)                                   │ every outside command
                                               ▼
                                 one door: checked, recorded, run
                                               │
                         followed until verified, written to the record
```

- Scripts watch at no model cost; a model is paid only when a script finds something.
- Agents think in a container that holds no login.
- Every outside command goes through one door that checks it against the grant and records it.
- What the town may change on its own is a level, earned per job from that record.
- A Work is followed after its answer until the change is verified.
- What the town knows is Markdown in git, in the town folder, yours to read and edit.
- Everything is durable: a restart picks up where it stopped, and a wait for you survives it.

Details, for people and for agents: [`docs/`](docs/README.md).

## Quick start

You need Linux or macOS, Docker with Compose v2 (running), git, make, and
[Claude Code](https://docs.claude.com/en/docs/claude-code) on an account that can make a
long-lived token (`claude setup-token`). Go is not needed. No sudo.

In a Claude Code session, say:

```
Install pw-town from https://github.com/asitha-w/pw-town (follow its INSTALL.md)
and set up a town for me with /pw.
```

Claude clones the source, builds `pw` and the town's image (`pw` goes to `~/.local/bin`), installs
the `/pw` skill and follows it: it asks which folder is the town, shows the logins it found, and
adds each one you say yes to as a read-only connection. Two things you type yourself: the Claude
token (`! pw secret claude`) and a login that opens a browser (`! pw connection login gh`). From
then on, `/pw` in any session is the town's front desk.

[`INSTALL.md`](INSTALL.md) has the same steps by hand, updating, and runners on other machines.

## License

MIT. See [`LICENSE`](LICENSE).
