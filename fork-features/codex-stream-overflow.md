### codex-stream-overflow · Keep Codex turns alive after oversized notifications

- **Status:** planned
- **Verdict:** public
- **PR:** —
- **Gap:** A cumulative turn diff can exceed the bounded stdout scanner and end a healthy turn.
- **Upstream checked:** eec63d913dfb7a1232e48b514c738de6f8ec41e1 2026-12-27; nearest: https://github.com/multica-ai/multica/pull/8858; lacks: live stdout notification recovery (that PR handles persisted usage scans).
- **Reproduce:** Run `go test ./pkg/agent -run 'TestCodex(InitializeOptsOutOfTurnDiff|ExecuteSkipsOversizedNotification)$'` from `server` without this patch.
- **Scope:** Opt out of unused diff notifications; drain oversized stdout records, log method and wire bytes, skip notifications, and preserve RPC overflow failures. The envelope observer retains only bounded top-level strings.
- **Retire when:** Upstream opts out of cumulative diffs and safely drains oversized notifications while preserving RPC failure semantics.
- **Rollback:** Revert this change; large notifications may terminate turns again. No stored data changes.
