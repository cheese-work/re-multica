### agent-role-variants · Require an explicit override to create a role-variant agent

- **Status:** delivered
- **Verdict:** public
- **PR:** #190
- **Gap:** An active agent can acquire a suffix-named variant through create, copy, rename or restore.
- **Reproduce:** Create an active agent named Builder, then create Builder (Alternate) without an override. Expect a conflict. Check the explicit override and ordinary copy controls in `TestAgentRoleVariantGuard`.
- **Retire when:** Upstream prevents unintended role variants with equivalent copy and override behavior.
- **Rollback:** Revert the PR to remove the name guard. Existing agents remain readable.
- **Upstream checked:** 8f1ec349fd3bc656bf82721ea9264badc3b361f8 2026-12-28; nearest: none (searched: role variant, allow_role_variant, agent copy); lacks: a role-variant check on agent writes.
