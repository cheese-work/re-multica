### workspace-setup-manifest · Preview metadata for workspace setup

- **Status:** delivered
- **Verdict:** public
- **PR:** #270
- **Gap:** The setup command writes to a destination and has no read-only source inventory for owners.
- **Reproduce:** Enable `workspace_onboarding` and request a workspace setup manifest as its owner. Confirm private and execution data stay out and a non-owner is refused. See `TestInspectWorkspaceTemplate`.
- **Retire when:** Upstream ships an equivalent read-only metadata projection with the same owner and field restrictions.
- **Rollback:** Disable `workspace_onboarding` or revert the PR. The preview stores no data.
- **Upstream checked:** 8f1ec349fd3bc656bf82721ea9264badc3b361f8 2026-12-28; nearest: https://github.com/multica-ai/multica/pull/3132; lacks: the owner-only metadata projection used by setup preview.
