### runtime-fallback-quota · Move agents off a provider that is out of quota, keeps rate limiting, or is held by its daemon

- **Status:** delivered
- **Verdict:** public
- **PR:** #170
- **Gap:** The ordered runtime list leaves only a runtime that cannot be reached. A provider that refuses work leaves its runtime online, so queued work waits on it.
- **Reproduce:** Give an agent two runtimes on different providers and fail one run on the first with a quota error. Without the patch the agent stays. `TestRuntimeFallbackMovesOffAnExhaustedProvider` covers the move.
- **Retire when:** Upstream moves waiting work to another provider on quota or rate-limit failures and returns it when the provider answers again.
- **Rollback:** Unset `runtime_fallback_enabled` to record moves without applying them, or revert the PR; it has no migration.
- **Upstream checked:** 62f5ebd493922ad107841ee5450c149d7f3d009a 2026-12-26; nearest: https://github.com/multica-ai/multica/pull/8579; lacks: it is open and unmerged, so upstream main has no quota or rate-limit trigger.

## Daemon provider holds

The daemon reports the opening time of each provider/profile hold for every
runtime in that scope, over WebSocket, single HTTP and batch HTTP heartbeats.
A hold open for more than 60 seconds blocks that runtime with reason
`provider_held`. Holds of 60 seconds or less do not trigger a move. Another
profile or machine on the same provider is not blocked by this signal.

A lifted hold clears on the next heartbeat. The existing 10-minute
`runtimeFallbackStable` interval still gates return to a preferred runtime.
The timestamp is stored in runtime metadata; no migration is needed. Missing
reports from old daemons add no database query and do not introduce holds.
An explicit empty report from a current daemon clears its previous hold.
Automatic moves still require `runtime_fallback_enabled`; otherwise the
existing planner only records what it would do.

`TestRuntimeFallbackProviderHold` covers the threshold, provider selection,
scope isolation, stable return and disabled flag. `TestProviderHoldHeartbeats`
and `TestProviderHoldHeartbeatStorage` cover all three transports and recovery.
Roll back with the existing flag or by reverting this follow-up; the extra
metadata key is inert without the query and is cleared by a current daemon's empty report.

A provider with its own turn probe continues probing when fallback has emptied
its queue, so recovery can clear the hold. For providers tested by queued tasks,
a due probe stops blocking the server's fallback planner; the existing stable
interval still gates return, and the daemon admits only one probe task.
