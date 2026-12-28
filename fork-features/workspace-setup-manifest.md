### workspace-setup-manifest · Inspect, plan and start workspace setup safely

- **Status:** delivered
- **Verdict:** public
- **PR:** #270
- **Gap:** Workspace setup needs an owner-only metadata inventory and a plan that can be previewed before any writes. Starts need to be retryable, and unready targets must stay inactive.
- **Scope:** #270 adds the read-only manifest. #277 previews a revisioned setup plan with proposed IDs, dependency gaps and conflicts without reserving the slug or creating entities. #287 records an owner-scoped, idempotent start and leases the target slug until the plan expires. #293 prevents execution and automation in unready targets while allowing human metadata edits, even after the lease expires or onboarding is disabled.
- **Reproduce:** Enable `workspace_onboarding` and request a manifest as the source owner. Check that private and execution data are omitted and non-owners are refused (`TestInspectWorkspaceTemplate`). Preview a plan and verify that it creates no entities (`TestPlanWorkspaceSetup_ConflictsReferencesAndReadOnly`). Start twice with the same idempotency key and verify that both calls return the same receipt (`TestWorkspaceSetup_StartRetry`). Verify an unready target refuses execution and still allows human edits (`TestSetupQuarantineBoundaries`, `TestSetupQuarantineHumanWrites`).
- **Retire when:** Upstream offers equivalent owner-scoped metadata inspection, read-only planning, resumable starts with slug leases, and readiness checks at execution boundaries.
- **Rollback:** Disable `workspace_onboarding` to stop new starts. Keep the readiness checks and setup records while any target is unready. Account for existing receipts and leased slugs before reverting the setup code or migrations.
- **Upstream checked:** 8f1ec349fd3bc656bf82721ea9264badc3b361f8 2026-12-28; nearest: https://github.com/multica-ai/multica/pull/3132; lacks: owner-scoped setup inspection and planning, retryable slug reservation, and readiness enforcement for setup targets.
