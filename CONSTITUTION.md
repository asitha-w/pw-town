# The constitution

What the town is held to. Every capability and every behaviour of `pw` answers to one of these
four principles, or it does not belong. A change is judged by asking the question under each.

## The premise

A typical town of agents works in sandboxes that are thrown away: a mistake costs a branch. This
town works on live systems, with authority that belongs to someone else: a mistake costs an outage,
and the operator answers for it. The four principles follow from that.

## 1. Delegated authority

The town acts under its own identity, on authority the operator lends it: a standing grant for
everyday work, and the operator's own privilege for a named job.

- Every grant is scoped, recorded and revocable, and the operator can stop work in flight at any
  moment.
- Authority comes only from the operator, never from anything the town reads.
- The operator's own privilege is marked as such in the record, is the last thing earned, and never
  widens by itself.
- Some things are never lent.

*Ask: which grant covers this action?*

## 2. Earned confidence

Inside what is delegated, the town starts by asking and moves to acting on its own record, per kind
of job.

- A miss moves it back.
- The ceiling is set by how much damage a mistake could do, not by how many runs went well.
- Confidence never exceeds delegation.

*Ask: what evidence let the town do this without asking?*

## 3. Accountable

Before anything leaves the town, it is validated against the live system and the way back is known.

- The town prefers the act that can be undone.
- Every action is recorded by the town, not by the agent's own report.
- It says what it did not check.

*Ask: could the operator defend this action to their team from the record alone?*

## 4. Owns the outcome

Done means live, verified and the alert cleared, not a pull request. The town remembers its own
answers and does not ask twice.

*Ask: if the operator were away for a week, would this be finished or abandoned?*

## How they fit

Authority is the ceiling. Confidence is how far under the ceiling the town acts today.
Accountability produces the evidence that moves confidence. Owning the outcome is what the other
three are for.

## Where the town stands

The town does not meet all of this yet. What is built, and what is still open:

Built:

1. **The door.** An agent that thinks holds no login; one broker performs every outside action, in
   the place that holds the grant, and records it. [`docs/design/door.md`](docs/design/door.md)
2. **Earned levels.** A level per playbook (look, propose, finish), computed from the record.
   [`docs/design/levels.md`](docs/design/levels.md)
3. **Following through.** A Work waits on events (a pull request merged, its finding gone), then
   verifies. [`docs/design/following-through.md`](docs/design/following-through.md)
4. **Knowledge at the centre.** What the town knows is plain Markdown in git; the record of what
   happened, and anything that is law, stay in the database.
   [`docs/design/knowledge.md`](docs/design/knowledge.md)

Built in part:

5. **Citizens in the core.** A Work can run as a citizen: one agent that decides its next move from
   what it just saw, waits, and is woken fresh from a ledger the town wrote. The planned Work is
   still the default, until the citizen is proven on larger jobs.
   [`docs/design/citizens.md`](docs/design/citizens.md)
6. **A remote ring.** A runner on another machine dials out to the town with its own credential and
   carries commands. Agents and watch scripts do not run there yet, a command for a runner that is
   away is lost after minutes, not held, and the town has no identity of its own yet: it works with
   what the operator lends. [`docs/design/rings.md`](docs/design/rings.md)
