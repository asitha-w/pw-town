# Documentation

Each file answers one question. The code, and `pw --help` built from the same checkout, are the
truth when a doc disagrees.

| File | What it answers |
|---|---|
| [`../CONSTITUTION.md`](../CONSTITUTION.md) | What the town is held to, and how far it meets that today. |
| [`constitution-map.md`](constitution-map.md) | Each capability held against the four principles, with where it is in the code and its gaps. |
| [`../INSTALL.md`](../INSTALL.md) | How to install, update and move a town, and add a runner on another machine. |
| [`using.md`](using.md) | How a town runs day to day: what starts a Work, the commands, connections, health. |
| [`../SECURITY.md`](../SECURITY.md) | The trust line, what a worker, a remote runner and the page can and cannot reach. |
| [`design/door.md`](design/door.md) | How a worker's command reaches a system: the broker, the floor, namespaces. |
| [`design/levels.md`](design/levels.md) | How a playbook earns look, propose and finish, and what a connection's `changes` sets. |
| [`design/following-through.md`](design/following-through.md) | What a Work does after its answer until it is verified, and settled findings. |
| [`design/knowledge.md`](design/knowledge.md) | Town knowledge as Markdown files in git: who writes, hand edits, the review mark. |
| [`design/citizens.md`](design/citizens.md) | A Work run by one agent woken from a ledger, and what it does not do yet. |
| [`design/rings.md`](design/rings.md) | The runners, the remote ring, and the tokens each may use. |
| [`../CONTRIBUTING.md`](../CONTRIBUTING.md), [`../CLAUDE.md`](../CLAUDE.md) | How to build and test, and the rules for working in this repository. |

The skills the agents follow ship inside the binary, under
[`../assets/skills/`](../assets/skills/): `pw` (the front desk in the person's session), `mayor`,
`worker` and `citizen`.
