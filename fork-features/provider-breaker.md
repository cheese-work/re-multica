### provider-breaker · Hold claims while a model provider is failing

- **Status:** delivered
- **Verdict:** public
- **PR:** #149
- **Gap:** When a model provider stops answering, upstream keeps claiming queued tasks and each one starts and fails.
- **Reproduce:** At the pin, `server/internal/daemon/provider_breaker.go` does not exist. Its tests require the daemon to stop claiming for a failing provider and to resume once it answers.
- **Scope:** `server/internal/daemon/provider_breaker.go`, the Codex test turn, the held-queue line in `multica daemon status`, and the repeated-failure notice on the agent page. Later: #162, #187.
- **Retire when:** Upstream stops claiming for a failing provider and resumes by itself, and the same tests pass against it.
- **Rollback:** Revert the PRs. No schema change.
- **Upstream checked:** 8398936ae8ac2a9bde52dd9bb63392debbb6ec19 2026-12-26; nearest: none (searched: provider circuit breaker, hold claims, repeated provider failures); lacks: any hold on claims while a provider fails
