### runtime-fallback-quota · Move agents off a provider that is out of quota or keeps rate limiting

- **Status:** delivered
- **Verdict:** public
- **PR:** #170
- **Gap:** The ordered runtime list leaves only a runtime that cannot be reached. A provider that refuses work leaves its runtime online, so queued work waits on it.
- **Reproduce:** Give an agent two runtimes on different providers and fail one run on the first with a quota error. Without the patch the agent stays. `TestRuntimeFallbackMovesOffAnExhaustedProvider` covers the move.
- **Retire when:** Upstream moves waiting work to another provider on quota or rate-limit failures and returns it when the provider answers again.
- **Rollback:** Unset `runtime_fallback_enabled` to record moves without applying them, or revert the PR; it has no migration.
- **Upstream checked:** 62f5ebd493922ad107841ee5450c149d7f3d009a 2026-12-26; nearest: https://github.com/multica-ai/multica/pull/8579; lacks: it is open and unmerged, so upstream main has no quota or rate-limit trigger.
