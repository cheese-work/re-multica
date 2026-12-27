### readonly-module-cache-trash · Remove read-only module caches from daemon trash

- **Status:** delivered
- **Verdict:** public
- **PR:** #334
- **Gap:** Trash deletion only makes task-cache writable; Go module caches elsewhere in a run remain stuck in trash.
- **Reproduce:** From server, run `go test ./internal/daemon -run TestTrashRemovesReadOnlyModuleCaches -count=1` as a non-root user without the fix. Both startup trash draining and synchronous deletion fail on nested 0555 directories outside task-cache.
- **Scope:** `server/internal/daemon/gc_trash.go` walks through os.Root, makes real directories owner-writable before visiting children and unlinks symlinks or junctions without chmodding their targets. Removes the task-cache-only purge special case. No setting changes.
- **Retire when:** Upstream safely removes read-only directories anywhere in a staged trash entry.
- **Rollback:** Revert this change; read-only module caches outside task-cache remain staged for later retry.
- **Upstream checked:** eec63d913dfb7a1232e48b514c738de6f8ec41e1 2026-12-27; nearest: none (searched: gc-trash, module cache permission, go-mod permission); lacks: writable directory preparation in removeTreeLinkSafe.
