### task-cache-isolation · Isolate and purge per-task tool caches

- **Status:** delivered
- **Verdict:** public
- **PR:** #33
- **Gap:** Shared tool caches grow across runs without a per-task cleanup boundary.
- **Reproduce:** Enable `MULTICA_TASK_CACHE_ISOLATION` and run a task that writes a tool cache. Check that the task receives cache paths under its own directory and that the daemon purges that directory at completion. See `task_cache_isolation_test.go`.
- **Retire when:** Upstream can isolate and clean task caches while respecting explicit cache overrides.
- **Rollback:** Unset `MULTICA_TASK_CACHE_ISOLATION`; revert the PR to remove the feature.
- **Upstream checked:** 8f1ec349fd3bc656bf82721ea9264badc3b361f8 2026-12-28; nearest: https://github.com/multica-ai/multica/pull/7855; lacks: the merged daemon has no equivalent opt-in isolation for multiple tool caches.
