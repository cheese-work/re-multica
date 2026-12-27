### prompt-cache-alarm · Detect prompt-cache drops and route around the affected runtime

- **Status:** delivered by #229, revised by RC-925
- **Verdict:** public
- **Gap:** The daily per-agent cache notification cannot isolate a bad runtime or stop new work there.
- **Scope:** The hourly observer logs low cache by runtime and provider and writes the previous ICT day's list-price cost of large low-cache runs to `runtime_cache_low_hit_usd`. Missing rates produce a null total. The hourly log and existing fallback move record replace the daily per-agent inbox notification.
- **Hold:** Three consecutive completed runs of at least 500,000 total input tokens, each below 70% cache reads, within one trailing hour. A healthy large run breaks the streak. Smaller runs are ignored. The shared SQL check fences admission and guides the existing runtime order. Holds start after 48 hours of observation in workspaces using runtime fallback. The existing healthy-entry timer gates the return after recovery or expiry.
- **Reproduce:** `TestRuntimeCacheHoldAdmissionAndFallback`, `TestRuntimeCacheDailyListPrice` and `TestCacheAlarmJobChecksEachCompletedHour`.
- **Retire when:** Upstream has equivalent runtime-scoped cache monitoring and admission.
- **Rollback:** Disable runtime fallback for the workspace to suppress holds and automatic moves, or revert the PR. Apply the down migration after rolling back the server binary. Existing metric and inbox history stays readable.
- **Upstream checked:** 0ab6397e7bcb02bd20421d05b39d40a2ce02a88d 2026-12-28. [Cache analytics](https://github.com/multica-ai/multica/pull/12609), [runtime fallback](https://github.com/multica-ai/multica/pull/8579) and [failover chain](https://github.com/multica-ai/multica/pull/12114) cover visibility or provider errors.
