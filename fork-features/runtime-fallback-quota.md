### runtime-fallback-quota · Move agents off a provider that is out of quota, keeps rate limiting, or is held by its daemon

- **Status:** delivered
- **Verdict:** public
- **PR:** #170
- **Gap:** The ordered runtime list leaves only a runtime that cannot be reached. A provider that refuses work leaves its runtime online, so queued work waits on it.
- **Reproduce:** Give an agent two runtimes on different providers and fail one run on the first with a quota error. Without the patch the agent stays. `TestRuntimeFallbackMovesOffAnExhaustedProvider` covers the move.
- **Retire when:** Upstream moves waiting work to another provider on quota or rate-limit failures and returns it when the provider answers again.
- **Rollback:** Unset `runtime_fallback_enabled` to record moves without applying them, or revert the PR; it has no migration.
- **Upstream checked:** f49c6daa93f158e65c60e33bbc78bda13a92be9d 2026-12-30; nearest: https://github.com/multica-ai/multica/pull/8931; lacks: proactive cross-provider moves and priority admission.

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

## Human provider limits

Submit a full replacement through the workspace settings approval flow.
For example, with a future RFC3339 deadline, use this settings value.

```json
{"provider_limits":{"enabled":true,"claude":{"mode":"saver","reason":"Reserve capacity for reviews","until":"2030-01-01T00:00:00Z"}}}
```

Keys are runtime providers (`claude` and `codex`). Omitted providers,
`normal` and expired entries are unrestricted. Both limited modes prefer
an unrestricted runtime from the saved order when fallback is enabled.
With no alternative, `saver` admits urgent and high priority, direct human
requests and assigned agent reviews. `stop` parks all new starts.
Running work continues. A later poll admits queued work after expiry.
Approve `{"provider_limits":{"enabled":false}}` to clear both limits.
Replay `TestProviderLimitMove`, `TestProviderLimitRace` and
`TestProviderLimitMixed` against a migrated test database.
