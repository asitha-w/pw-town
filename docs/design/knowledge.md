# Knowledge at the centre

What the town knows is plain Markdown in git, one file per node, readable and editable with any
editor; git history is the audit of what the town knew and when. The record of what happened, and
anything the town's rules are computed from, stay in Postgres. This page says how `pw` does that.

## The folder

`<town>/knowledge/` is a git repository of its own, beside `town.yaml`. One node is one file,
`knowledge/<type>/<slug>.md`, so `system/edge` is `knowledge/system/edge.md`. Nothing else lives
there: no secret, no command output, no record. The core reads and writes this format
(`internal/know/file.go`):

```markdown
---
type: system
title: edge
access: "ingress controller in namespace edge; kubectl through the cluster connection"
aliases: [ingress, gateway]
kind: cluster
---
# edge

Free text the operator writes: an intro, Gotchas, Runbooks. Kept as written.

## Links

- part_of [cluster](../system/cluster.md) [producer:inventory-kube]

## Decisions

- 2026-12-01 09:12:00Z TLS ends at the edge, never at the workload

## Log

- 2026-12-13 10:42:05Z [producer:work] work-7 (verified, from watch cert-expiry): rotated the certificate <!-- k: work:work_ab12_1:9f3e -->
```

- Frontmatter: `type`, `title`, `state` and the type's fields, keys sorted. The body field is the
  Markdown under the title, up to the first section the town reads (`## Links`, `## Decisions`,
  `## Context`, `## Log`).
- An entry is `- <date> <time>Z [<writer>] <text>`; the writer is left out for the operator
  (`human`); a context entry ends ` → <ref>`; more lines are indented two spaces; the idempotency key
  is an HTML comment at the end of the first line, invisible when the file is shown. A line the
  operator adds by hand may be just `- <date> <text>` or `- <text>`: its time is the date, else the
  line before it, else the node's first commit.
- A link is an ordinary relative Markdown link under `## Links`, `- <rel> [<title>](../<type>/<slug>.md)`,
  with its writer in brackets when it is not the operator. `iwe` and any Markdown viewer follow it.
  On import the old `links:`, `systems:`, `people:` and `blocked_by:` frontmatter still read as links.
- A playbook's file shows `reviewed: <version> <time>` when the operator reviewed its current
  version. It is shown, never read (below).

One example per type: `system` above; `work`, `person` and `playbook` are in
`internal/know/testdata/town/`, which the tests read and write.

## What is truth, and where

| Data | Truth | Index / cache |
|---|---|---|
| A node: title, state, fields, body; its decisions, context and log; its links | the file | `knowledge.nodes`, `entries`, `edges` (search, validation, joins) |
| When a node changed, by whom, how often | git (`Writer:` trailer, commit time, commit count) | `updated_at`, `updated_by`, `version` |
| Types | the binary (`internal/know/types/*.json`) | `knowledge.types` |
| The review of a playbook version | `knowledge.reviews` (law) | the file's `reviewed:` line, for the reader |
| Outcomes, misses, calls, costs, watch runs | `town.record` | — |
| A live Work | DBOS, with `town.work` as the page's cache | its node, the ledger, for every later reader |

The index is derived. `pw know rebuild` deletes `knowledge.nodes`, `entries` and `edges` and reads
every file back in one transaction; `knowledge.reviews` and `knowledge.types` are not touched. At
every start, every minute and on `pw know check` the core compares each file's hash with the one the
index holds and reads in the files that differ, are new or are gone; an empty index is a full
rebuild. A core whose folder is not yet a git repository while its index holds nodes refuses to
start: that town has to move first (`scripts/move-knowledge.sh`). A node only the index has (it never was read
from a file nor written to one) is written out to its file and committed as its last writer's,
never taken as deleted: nothing that is only in the index is lost.

## One writer

Only the core writes the files and commits them. A write, whoever asks (the operator's session
through the API, a Mayor's playbook report, a Work's ledger, a watch's knowledge output), is
`know.Repo.Write`:

1. take the repository's lock (one writer at a time);
2. pick up any hand edit first (below);
3. in one transaction, the verbs: owners (`owner.go`), the type's schema, and the mask:
   anything shaped like a token is replaced before it reaches the index or a file;
4. the nodes the transaction touched are re-rendered from the index and written; a node whose file
   holds an edit that does not validate is not overwritten: the write is refused (409);
5. one commit of exactly those files (`git commit -- <paths>`), its message naming what and who:
   `Writer: producer:work`, `Work: work-7`, `Run: run-31` or `Writer: human (session)`;
6. the transaction commits. If the commit fails, the files are put back and nothing is written.
   If the transaction fails after the commit, the file is ahead and the next pick-up reads it in.

Agents never reach the folder: the core is the only container that mounts it
(`../knowledge:/town-rw/knowledge`, read-write). The core runs git with hooks off.

## A hand edit

A person editing a file, or `git pull`, is a write by the operator. The pick-up reads each changed
file and validates it: it parses; its folder is its type and its name a slug; its fields meet the
type's schema; every link points at a node that has a file and that the relation allows; no text
looks like a token; a deleted file is not linked from another. A valid file is indexed (writer
`human`) and, if git does not have it yet, committed as `Writer: human (hand edit)`. An invalid
file is left exactly as it is, its node keeps its last good form in the index, and the reason is
shown by `pw know check` and by `pw doctor` (problem `knowledge-invalid`) until it is fixed.

Owners (`x-owner`) bind the writers that come through the core: agents, watches and the session.
A hand edit is the operator's own and may change any field; what must not be settable by a file is
not in a file.

**A conflict** (an agent's write and a hand edit to the same node): the hand edit is picked up
first, committed as the operator's, and the agent's write is applied on top of it, checked against
it (a write that names the version it read gets 409 if the file moved). A hand edit that does not
validate holds the node: every write to it is refused until the operator fixes the file. The
core never merges text; git's history keeps both.

## The review mark

`knowledge.reviews (playbook, version, at)`: one row per playbook version the operator reviewed.
Only the session writes it (`pw know set playbook/<slug> reviewed=true`, which the API turns into a
review of the current version, with a log line `reviewed version <v>`). `reviewed` is not a field of
the playbook type: a Mayor's report that names it is refused as undeclared, and a file that says
`reviewed: true` changes nothing. The version is a hash of the playbook's text
([`levels.md`](levels.md)), so an edit to the text, through the API or in the file, is a new version
with no review row. A text put back word for word is its earlier version again: it keeps the
outcomes recorded for that version (they are keyed by it), but the write that puts it back deletes
that version's review row (`know.moved`), so it needs the operator's review again. A rebuild reads
the same text back and moves no version, so it keeps every review. The level (`flow.Standing`) reads
the table, never the file. A table, not `town.record`: the record has retention, and a review must
outlive it.

## A Work's ledger

A Work gets its node `work/<work-n>` in its first step, and code writes a log line, by
`producer:work`, from what the town recorded, at each milestone. A node is a Work's own only when
its log holds that Work's started (or ended) line, keyed by the Work's id, which carries the town;
when a node of the name is there and is not its own (carried from another town, made by hand or by
a watch), the Work takes `work/<work-n>-2`, `-3`, ... and never writes into the one it found
(`flow.WorkNode`). The line is found by its key alone, so `pw again` and a finding that comes back
read an earlier Work's node also after upkeep pruned its readable id. A Work that ended before the
ledger began (2026-12-13) has no such line: its node stays as it was, and `pw again` on it, or its
finding coming back, starts without it; name it with `pw ask --nodes` to have it read.

| Milestone | Line | Written in |
|---|---|---|
| started | title, source and key; the playbook, its version and level, or none | step `start` |
| read first | the earlier Work of the same finding, when one ended | step `start` |
| planned | the plan's steps | the state step of the plan |
| a wait opened, closed | the kind and the question; how it ended | the state steps around the wait |
| each change carried | connection and command, from its call record | the next milestone after it |
| answered | the answer, by the judge or the done rule | the state step of the answer |
| following | the pull request it waits on | the state step of following |
| ended / stopped | the outcome and how it closed; stage `done` | `finish`, also for `pw end` and `pw clear` |

One milestone is one commit. The lines are written inside steps the Work already records, keyed so a
replay writes nothing twice: no step is added to any Work's sequence, and a Work recorded before the
ledger existed gets its node at its next milestone. A Work stopped by the operator keeps the lines
it had and gets a last one. A Work started for a finding whose earlier Work ended (not `pw again`)
is given that Work's node first, as `pw again` is. A Work's answer also goes onto each system node
it concerns and onto the nodes it was started with (`pw ask --nodes`, its finding's, its earlier
Work's), never onto another node a search found: reading a node is not concerning it. `town.work`
stays the live cache the page reads.

## Watches write files too

A watch whose output is knowledge writes nodes as `producer:<watch>`, one commit per run that
changed something. Its nodes are the same nodes people curate (the inventory's `system/<cluster>`
is the card an operator adds `access` to; the sweep's `work/<repo>-<n>` is the issue they write
decisions on), so splitting them between a file and an index-only part would give one node two
truths. The volume is bounded by change, not by runs: a line whose fields are what the node has
writes nothing, and a log line with a key already there is a replay. What is high-volume about a
watch, each run with its output and findings, is `town.record`.

## Removed

The embedding columns, their vector indexes and the `vector` extension: nothing filled or read
them. `pw know dump` and `pw know load`: knowledge moves between towns as its folder (`git clone`).
The playbook field `reviewed` and the rule that unset it.

## What this does not do

- The core never pushes or pulls; a remote is the operator's to add, with their own credentials,
  never written into `knowledge/.git/config`.
- Token-shaped text is masked; prose quoting command output is not detectable and is only cut to
  the entry's size. What a worker printed stays in `town.record`.
- A link's time is not kept; its order in the file is.
- `pw know import` still writes through the API, one commit per write.
- The ledger is a summary from the record; the record (calls, costs, asks) is the evidence.
- Types live in the binary; a type only a database holds (none can be made today) moves with the
  database, not with the folder.
- Reviews are not in the folder: a town given another's knowledge by `git clone` starts with every
  playbook unreviewed.
