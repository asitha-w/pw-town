#!/usr/bin/env python3
# pw-watch: knowledge-compact
# every: 24h
# timeout: 2m
# output: threads
# respond: "Write one digest of the work nodes in details.nodes; all are about details.system. Read each with pw know describe <id>, run nothing else. Keep what is still true and useful: decisions, gotchas, fixes that worked, what replaced what; leave out who did what when. At most 1800 characters. End with a line Folds: and the ids of the nodes the digest covers."
"""Knowledge compaction: a system with many finished work nodes about it gets one finding, and the
responder writes a digest of them. Nothing is folded here: your session shows you the digest and,
on your yes, makes the digest node and folds the nodes into it (pw know fold), after which find
shows the digest instead of them and this finding goes away. Reads Town knowledge with the run's
own token; uses no login."""
import json, os, urllib.parse, urllib.request

MIN = 8   # fewer finished nodes about one system are left alone
MOST = 40  # nodes one digest covers


def get(path, **q):
    req = urllib.request.Request(os.environ["PW_CORE_URL"] + path + "?" + urllib.parse.urlencode(q),
                                 headers={"Authorization": "Bearer " + os.environ["PW_TOKEN"]})
    with urllib.request.urlopen(req, timeout=20) as r:
        return json.load(r)


for system in get("/v1/know/nodes", type="system", limit=500):
    sid = system["id"]
    nodes = [n["id"] for n in get("/v1/know/graph", about=sid, type="work", stage="done")["nodes"] if n["id"] != sid]
    if len(nodes) >= MIN:
        print(json.dumps({
            "key": "compact:" + sid,
            "summary": f"Knowledge: {len(nodes)} finished work nodes about {sid} can be folded into one digest",
            "details": {"system": sid, "nodes": sorted(nodes)[:MOST]},
            "nodes": [sid],
        }))
