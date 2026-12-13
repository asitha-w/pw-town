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

The town does not meet all of this yet. The known gaps, and the order they are closed in:

1. **The door.** An agent that thinks holds no login that can write; one broker performs every
   outside action, in the place that holds the grant, and records it.
2. **Earned levels.** A level per playbook (look, propose, finish), computed from the record,
   replaces the town-wide autonomy switch.
3. **Following through.** A Work waits on events (a pull request merged, an alert cleared), then
   verifies, in place of waiting for a person to type that it is done.
4. **Knowledge at the centre.** What the town knows is plain Markdown in git; the record of what
   happened, and anything that is law, stay in the database.
5. **Citizens in the core.** An agent decides its next move from what it just saw, and durability
   is something it stands on; today the workflow decides the order and the agent fills in a step.
6. **A remote ring.** A runner that dials out to the town with a token, always on, under the town's
   own identity.
