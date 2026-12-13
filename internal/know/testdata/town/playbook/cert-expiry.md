---
type: playbook
title: A certificate is about to expire
state: Renew it through its issuer, never by hand.
goal: the certificate is valid for more than 30 days and the watch's finding is gone
steps:
  - id: renew
    role: pr-author
    task: Find the certificate's issuer and renew it the way the issuer does; open a pull request if it is in git.
    uses:
      - cluster
when: the cert-expiry watch reports a certificate under 14 days
limits: never delete a secret; never renew by hand
---
# A certificate is about to expire

## Links

- applies_to [edge](../system/edge.md)

## Log

- 2026-12-02 10:00:00Z reviewed version 000000000000 <!-- k: reviewed:playbook/cert-expiry:000000000000 -->
