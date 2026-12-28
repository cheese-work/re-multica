### prompt-cache-alarm · Detect prompt-cache drops and route around the affected runtime

- **Status:** delivered
- **PR:** #229
- **Verdict:** public
- **Gap:** The daily per-agent cache notification cannot isolate a bad runtime or stop new work there.
- **Scope:** The hourly observer logs low cache and sends one inbox notice per runtime streak to each workspace owner and admin, including during the 48-hour observation period. It writes the previous ICT day's list-price cost of large low-cache runs to `runtime_cache_low_hit_usd`. Missing rates produce a null total.
- **Hold:** Three consecutive completed runs of at least 500,000 total input tokens within 24 hours, each below 70% cache reads. A healthy large run breaks the streak. A hold expires one hour after the latest low run. Smaller runs are ignored. The shared SQL check fences admission and guides the existing runtime order. Holds start after 48 hours of observation in workspaces using runtime fallback. The existing healthy-entry timer gates the return after recovery or expiry.
- **Reproduce:** `TestRuntimeCacheHoldAdmissionAndFallback`, `TestRuntimeCacheNotifiesManagersOncePerStreak`, `TestRuntimeCacheDailyListPrice` and `TestCacheAlarmJobChecksEachCompletedHour`.
- **Retire when:** Upstream has equivalent runtime-scoped cache monitoring and admission.
- **Rollback:** Disable runtime fallback for the workspace to suppress holds and automatic moves, or revert the PR. Apply the down migration after rolling back the server binary. Existing metric and inbox history stays readable.
- **Upstream checked:** 0ab6397e7bcb02bd20421d05b39d40a2ce02a88d 2026-12-28; nearest: https://github.com/multica-ai/multica/pull/12609; lacks: admission and failover based on a runtime cache drop.
