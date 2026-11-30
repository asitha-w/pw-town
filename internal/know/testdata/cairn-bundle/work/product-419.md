---
type: work
title: Usage-based pricing prototype for the product owner
state: "prototype deployed to the lab and demoed; parked until Ingrid picks a metering model"
stage: parked
resource: https://github.com/vanaheim/product/issues/419
env: [staging]
systems: [prototype-lab, order-api]
people: [ingrid]
blocked_by: []
gh_state: open
gh_updated: 2026-09-15T15:00:00Z
last_actor: me
updated: 2026-09-15
---
# Usage-based pricing prototype for the product owner

[prototype-lab](../systems/prototype-lab.md) · [order-api](../systems/order-api.md) · waits on [Ingrid](../people/ingrid.md)

## Decisions

- 2026-09-15 the prototype replays real data but never writes to order-api; pricing stays a read-only view until a model is chosen

## Context

- pricing notes: the three models, the replay method and the per-account numbers shown at the demo → ../../files/product-419/pricing-notes.md
- earlier Log, 1 session line(s) 2026-09-12 to 2026-09-12 → ../../files/product-419/log.md

## Log

- 2026-09-15 session 2c1a77b0: edited product-419/pricing-notes.md
