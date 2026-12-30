### workspace-stop · Stop new workspace runs and connector reads

- **Status:** delivered
- **Verdict:** public
- **PR:** #585
- **Gap:** Upstream has no workspace-wide switch that stops new runs and connector reads while reporting runs already in flight.
- **Reproduce:** Run `TestWorkspaceStop`, `TestWorkspaceStopPasskey`, and `TestWorkspaceStopConnectorRead` against a disposable PostgreSQL database. They cover refusal and recovery, authorization and in-flight visibility, and suppression of connector requests.
- **Scope:** Passkey-confirmed server controls for workspace owners and admins, task queue and configured connector admission, and an access-filtered list of ending runs. New work is allowed by default. Pending runs resume when Stop is lifted. A run that fails while Stop is active does not receive an automatic retry.
- **Retire when:** Upstream provides an equivalent passkey-confirmed workspace stop and resumes queued runs and connector reads when cleared.
- **Rollback:** Revert PR #585. Older server code ignores the two additive workspace fields. A schema rollback removes Stop state.
- **Upstream checked:** 4be41e52a018792c7c4ecd284596840ee4101ca8 2026-12-30; nearest: none (searched: workspace stop, pause agent runs, connector reads); lacks: a workspace-wide stop covering both run admission and connector reads.
