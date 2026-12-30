### capability-foundation · Built-in workspace capability decision

- **Status:** delivered
- **Verdict:** public
- **PR:** #316
- **Gap:** Built-in role decisions do not have a standalone action catalog.
- **Reproduce:** At the upstream pin, `server/internal/capability` is absent; the capability package tests cannot be run there.
- **Scope:** `server/internal/capability`, the connected-app request management caller, the Vault Projects Plugin API caller, and the existing `server/internal/ciguard` role-source baseline.
  RC-1387 (#662) adds passkey-confirmed per-member team connection access. Reverting #662 leaves its additive setting unused.
  The vault caller combines `vault.connect` with explicit project membership and the account allowlist.
- **Retire when:** Upstream supplies an equivalent built-in capability decision and the same compatibility tests pass against it.
- **Rollback:** Revert #316. No schema or data changes.
- **Upstream checked:** 568ef1a0b7d0eee26f6221e893c09ad3d9004760 2026-12-27; nearest: https://github.com/multica-ai/multica/pull/11371; lacks: a built-in workspace action catalog and equivalent compatibility baseline
