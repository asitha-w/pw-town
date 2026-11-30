#!/usr/bin/env python3
# pw-watch: crashloops
# every: 1m
# timeout: 30s
# respond: "Find why the pod crash loops: its logs, its events, the last rollout. Change nothing."
import json, subprocess

pods = json.loads(subprocess.check_output(["kubectl", "get", "pods", "-A", "-o", "json"]))
for p in pods["items"]:
    ns, name = p["metadata"]["namespace"], p["metadata"]["name"]
    for c in p.get("status", {}).get("containerStatuses", []):
        waiting = c.get("state", {}).get("waiting", {})
        last = c.get("lastState", {}).get("terminated", {})
        if waiting.get("reason") == "CrashLoopBackOff" or (c.get("restartCount", 0) >= 3 and last.get("reason") == "OOMKilled"):
            # the key is the workload, not the pod: a new pod of the same deployment is the same signal
            owner = name.rsplit("-", 2)[0] if p["metadata"].get("ownerReferences") else name
            print(json.dumps({"key": f"{ns}/{owner}/{c['name']}",
                              "summary": f"{ns}/{name} {c['name']}: {waiting.get('reason') or last.get('reason')}, {c.get('restartCount', 0)} restarts",
                              "details": {"ns": ns, "pod": name, "container": c["name"]}}))
            break
