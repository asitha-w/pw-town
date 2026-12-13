---
type: system
title: edge
access: ingress controller in namespace edge; kubectl through the cluster connection
aliases:
  - ingress
  - gateway
kind: namespace
---
# edge

The ingress in front of every public service. TLS ends here.

## Gotchas

- A certificate renewed by hand is overwritten at the next sync.

## Links

- part_of [cluster](../system/cluster.md) [producer:inventory-kube]

## Decisions

- 2026-12-01 09:12:00Z TLS ends at the edge, never at the workload
