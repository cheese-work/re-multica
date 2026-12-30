### outbound-text-gate · Check agent text before channel delivery

- **Status:** planned
- **Verdict:** public
- **PR:** —
- **Gap:** Channel providers have separate outbound repliers. They do not share a check that can hold a full text batch before delivery.
- **Scope:** `server/internal/outboundguard` receives the destination and final text chunks, checks the shared credential rules and server-supplied workspace terms, and requires a positive meaning check before delegating delivery. It has no channel binding.
- **Reproduce:** From `server/`, run `go test ./internal/outboundguard -run '^TestDispatch' -count=1` to replay a synthetic release message, a held draft and a classifier outage through a test adapter.
- **Retire when:** Upstream provides a shared server check before assistant text reaches a channel adapter and the replay passes with it.
- **Rollback:** Revert the package and its tests. This patch changes no channel registration or stored data.
- **Upstream checked:** f1decae6d078061f91ef6b96245836139eb16ff7 2026-12-29; nearest: https://github.com/multica-ai/multica/pull/9319; lacks: shared outbound content checks and destination-bound release.
