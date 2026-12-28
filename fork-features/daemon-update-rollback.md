### daemon-update-rollback · Restore the previous daemon after a failed or interrupted update

- **Status:** delivered
- **Verdict:** public
- **PR:** #184
- **Related PRs:** #185. Restore the prior installation after a failed candidate start.
- **Gap:** Upstream replaces the daemon binary and restarts into it. If the new binary cannot start, hangs, or the machine stops halfway, nothing puts the previous binary and config back, and nothing stops the bad release from being tried again.
- **Reproduce:** At the pin, `server/internal/daemon/updatetx` does not exist. Its tests kill a helper process at each durable step and require the previous or the verified new executable afterwards.
- **Scope:** `server/internal/daemon/updatetx` (journal, one-start launch guard, atomic swap with a `.prev` copy, config restore that keeps a refreshed token, one restore, blocked state, alert outbox). The caller supplies the release quarantine. Unix only. Nothing calls it: no supervisor adapter, command or automatic activation ships here.
- **Retire when:** Upstream verifies a new daemon after restart and restores the previous installation when it fails.
- **Rollback:** Revert the PRs. No schema, config key or running behavior changes.
- **Upstream checked:** 8398936ae8ac2a9bde52dd9bb63392debbb6ec19 2026-12-26; nearest: none (searched: daemon update rollback, restore previous binary, updatetx); lacks: any restore of the previous daemon after a failed update
