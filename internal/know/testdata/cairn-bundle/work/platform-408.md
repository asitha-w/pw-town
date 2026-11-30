---
type: work
title: Rotate the VPN certificate authority and close the legacy SSO endpoint
state: "change prepared and reviewed; blocked on Sindre approving a maintenance window, and on the two on-prem installs upgrading first"
stage: blocked
resource: https://github.com/vanaheim/platform/issues/408
env: [prod]
systems: [edge, secrets]
people: [sindre]
blocked_by: []
gh_state: open
gh_updated: 2026-09-14T10:00:00Z
last_actor: sindre
updated: 2026-09-14
priority: 2
priority_by: human
---
# Rotate the VPN certificate authority and close the legacy SSO endpoint

[edge](../systems/edge.md) · [secrets](../systems/secrets.md) · waits on [Sindre](../people/sindre.md)

## Decisions

- 2026-09-12 CA rotation and SSO closure share one window: one announcement, one rollback plan

## Context

## Log

- 2026-09-12 session 77b1e9d4: commented on platform#408
