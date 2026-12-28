### agent-setup-projections · Role-aware setup replies

- **Status:** delivered
- **Verdict:** public
- **PR:** #256
- **Gap:** Workflow and agent read projections need consistent role filtering and explicitly partial realtime payloads.
- **Reproduce:** Run the setup marker and redacted-save regression tests in `server/internal/handler/agent_setup_access_test.go`.
- **Scope:** Agent and workflow response projections, partial-reply signal, and client cache regression tests.
- **Retire when:** Upstream supplies equivalent role-aware replies and passes the same marker and editor guards.
- **Rollback:** Revert this patch; no schema change.
- **Upstream checked:** 62f5ebd493922ad107841ee5450c149d7f3d009a 2026-12-26; nearest: none (searched: workflow guest, agent setup); lacks: consistent role-aware setup projections.
