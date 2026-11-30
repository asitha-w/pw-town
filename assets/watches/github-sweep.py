#!/usr/bin/env python3
# pw-watch: github-sweep
# every: 1h
# timeout: 60s
# output: knowledge
# max_output: 512kb
"""The GitHub sweep, ported from Cairn crn/github.py (MIT): open issues assigned to you and
open PRs that ask for your review become work nodes work/<repo>-<number>; each run refreshes
gh_state and gh_updated, logs a line when GitHub shows a change, and logs PRs that wait for your
review. A priority is proposed from a label such as P1 or priority:2 (priority_by: sweep); the core
drops it on a node whose priority you set. The name must stay github-sweep: the work type gives
gh_state, gh_updated, last_actor and priority to producer:github-sweep.
Left out from Cairn: the lookup of other issues and PRs a node points at (a watch does not read
knowledge), your own PRs, reviewers, last_actor (gh search does not return it), the graph."""
import json, re, subprocess

FIELDS = "repository,number,title,state,updatedAt,url,labels"
PRIO = re.compile(r"(?i)p(?:riority)?[:\s-]?([1-9])")


def search(kind, *flags):
    out = subprocess.check_output(["gh", "search", kind, *flags, "--json", FIELDS, "--limit", "200"])
    return json.loads(out)


def line(it, log, key):
    repo = it["repository"]["nameWithOwner"].split("/")[1]
    node = "work/" + re.sub(r"[^a-z0-9]+", "-", repo.lower()).strip("-") + "-" + str(it["number"])
    fields = {"gh_state": it["state"].lower(), "gh_updated": it["updatedAt"], "resource": it["url"]}
    for label in it.get("labels") or []:
        m = PRIO.fullmatch(label.get("name", ""))
        if m:
            fields.update(priority=int(m.group(1)), priority_by="sweep")
            break
    print(json.dumps({"node": node, "type": "work", "title": it["title"][:120], "fields": fields, "log": log, "key": key}))


for it in search("issues", "--assignee=@me", "--state=open"):
    line(it, f"GitHub: {it['state'].lower()}, updated {it['updatedAt']}", f"gh:{it['url']}:{it['updatedAt']}")
for it in search("prs", "--review-requested=@me", "--state=open"):
    line(it, f"waits for your review (updated {it['updatedAt']})", f"review:{it['url']}:{it['updatedAt']}")
