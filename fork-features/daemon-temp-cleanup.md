### daemon-temp-cleanup · Remove temp folders of killed daemons and list shared tool caches in the gc dry run

- **Status:** delivered
- **Verdict:** public
- **PR:** #105
- **Gap:** Agent configuration, logs, pooled-session folders and the folders of probes, model discovery and delivery checks in the system temp dir are removed only by the process that made them, so a killed daemon leaves them forever. Daemon start removes every ZCode provider and Antigravity MCP credential folder, including those of a daemon that still runs. The Go, npm, pnpm, uv and Gradle caches that runs fill are not reported anywhere.
- **Reproduce:** At the pin, `server/pkg/agent/run_temp_test.go`, `server/internal/daemon/run_temp_test.go` and `server/internal/daemon/gc_shared_caches_test.go` fail: nothing sweeps these entries, and `multica daemon gc --dry-run` lists neither them nor the caches.
- **Scope:** Entries owned by the daemon's user whose daemon (named by PID) is gone and that did not change for 24 hours; MCP and provider credentials do not wait. Entries without a PID, credentials included, follow `MULTICA_GC_TASK_TEMP_LEGACY_TTL`. Nothing is swept on Windows. Shared caches are only listed, with size, last write and a prune command, and never deleted.
- **Retire when:** Upstream removes the same leftovers without touching those of a live daemon, and reports the shared caches.
- **Rollback:** Revert the PR. Entries named with a PID then stay until removed by hand.
