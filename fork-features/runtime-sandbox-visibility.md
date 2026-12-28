### runtime-sandbox-visibility · Report current launcher sandbox configuration

- **Status:** planned
- **Verdict:** public
- **PR:** —
- **Gap:** The runtime and agent screens do not show whether the local launcher's sandbox is enabled.
- **Reproduce:** Change the sandbox setting for a registered runtime, then read its machine and agent pages.
- **Scope:** Collect the current setting via registration and heartbeat, store it in runtime metadata, and display fresh readings with a warning for ordinary runtimes reporting off. Missing or expired readings are unknown.
- **Retire when:** Upstream shows daemon-reported sandbox state per runtime with freshness and explicit maintenance purpose.
- **Rollback:** Revert the display and report hooks. Older clients ignore the optional metadata.
- **Upstream checked:** 17a9c4a2d869a969298a65ae94cb60f5c320afe1 2026-12-28; nearest: none (searched: runtime docs, sandbox status issues and PRs, daemon and web source); lacks: daemon-reported sandbox visibility.
