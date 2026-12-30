### run-room-audit · Record run project and initial human for diagnostics

- **Status:** planned
- **Verdict:** public
- **PR:** —
- **Gap:** Run diagnostics need a stable snapshot of project and initiating human.
- **Reproduce:** `go test ./internal/handler ./internal/service -run 'TestRunRoom|TestAutopilotDispatch_PrivateProjectNeedsTheRunsHuman'` against a disposable migrated database.
- **Retire when:** Upstream provides equivalent run provenance and structured observations.
- **Rollback:** Revert the server change. The additive columns can remain.
- **Upstream checked:** d4160da3465dedbbec3171ad9bb1868b0ce3a406 2026-12-29; nearest: https://github.com/multica-ai/multica/issues/5048; lacks: an equivalent run provenance snapshot.
