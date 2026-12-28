### run-timeline · A run's timeline on the agent page: skills, MCP servers, machines and the handoff note

- **Status:** delivered
- **Verdict:** public
- **PR:** #195
- **Gap:** A run's transcript lists every message of one run. Nothing shows when the run used each skill or MCP server, or joins the runs of one piece of work that was handed from one machine to another.
- **Reproduce:** Drain a machine while an agent works on an issue, then open the agent. At the pin each run has only its own transcript. `run-timeline.test.ts` and `agent-run-timeline.test.tsx` do not exist at the pin and fail without `packages/views/agents/run-timeline.ts`.
- **Retire when:** Upstream shows one timeline across the machines a run moved between, with the handoff note.
- **Rollback:** Revert the PR. It adds no endpoint, no migration and no stored data.
- **Upstream checked:** 62f5ebd493922ad107841ee5450c149d7f3d009a 2026-12-26; nearest: https://github.com/multica-ai/multica/pull/7400; lacks: a time axis of one run's skill and MCP use, joined across machines, with the handoff note
