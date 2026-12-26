### live-agent-map · Live call counts and a "now" marker on the agent map

- **Status:** delivered
- **Verdict:** public
- **PR:** #222
- **Gap:** The agent map counts finished runs only. While an agent works, nothing on its page shows what the run has used so far or what it uses now.
- **Reproduce:** Open an agent while it works on an issue. At the pin the page has no map. The "while a run is live" tests in `agent-map-section.test.tsx` fail without `packages/views/agents/use-run-log.ts`.
- **Retire when:** Upstream shows on the agent page what a run in progress uses, with the call in flight.
- **Rollback:** Revert the PR. It adds no endpoint, no migration and no stored data.
- **Upstream checked:** 62f5ebd493922ad107841ee5450c149d7f3d009a 2026-12-26; nearest: https://github.com/multica-ai/multica/pull/7400; lacks: calls of a run in progress on the agent page, with the call in flight
