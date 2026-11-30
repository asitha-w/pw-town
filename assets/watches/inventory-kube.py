#!/usr/bin/env python3
# pw-watch: inventory-kube
# every: 24h
# timeout: 2m
# output: knowledge
# max_output: 1mb
"""The inventory: one system node per cluster (system/<context>, kind cluster), per
namespace (kind namespace, part_of the cluster) and per deployment, statefulset or daemonset
(kind workload, part_of its namespace). Every line says links_complete, so a workload that is gone
loses its part_of link; its node stays (knowledge is not pruned). kube-* namespaces are skipped.
access is not written: the system type gives it to you, not to a producer."""
import json, re, subprocess


def slug(s):
    return re.sub(r"[^a-z0-9]+", "-", s.lower()).strip("-")


ctx = subprocess.check_output(["kubectl", "config", "current-context"], text=True).strip()
items = json.loads(subprocess.check_output(["kubectl", "get", "ns,deploy,sts,ds", "-A", "-o", "json"]))["items"]
cluster = "system/" + slug(ctx)
out = [{"node": cluster, "type": "system", "title": ctx, "fields": {"kind": "cluster"}, "links_complete": True}]
for it in items:
    meta = it["metadata"]
    if it["kind"] == "Namespace":
        ns, name = meta["name"], None
    else:
        ns, name = meta["namespace"], meta["name"]
    if ns.startswith("kube-"):
        continue
    nsnode = f"{cluster}-{slug(ns)}"
    if name is None:
        out.append({"node": nsnode, "type": "system", "title": f"{ns} (namespace on {ctx})", "fields": {"kind": "namespace"},
                    "links": [{"rel": "part_of", "to": cluster}], "links_complete": True})
    else:
        out.append({"node": f"{nsnode}-{slug(name)}", "type": "system", "title": f"{name} ({ns})",
                    "fields": {"kind": "workload"}, "links": [{"rel": "part_of", "to": nsnode}], "links_complete": True})
for line in out:
    print(json.dumps(line))
