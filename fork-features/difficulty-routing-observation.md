### difficulty-routing-observation · Observe deterministic run difficulty

- **Status:** delivered
- **Verdict:** public
- **PR:** #354
- **Gap:** Existing presets require an explicit selection; no deterministic automatic-choice observation is kept with a task.
- **Reproduce:** Claim an issue task and inspect its context for `difficulty_routing`. With terminal usage and known prices, compare list rates on the same observed tokens. Missing evidence leaves the USD difference null.
- **Scope:** A workspace can opt in to Astra for fresh hard Codex issue runs that use the automatic router. The daemon keeps the stored model on resume and can retry a refused model selection with the agent's base model before work starts. The hourly check compares actual usage with the claim decision.
- **Retire when:** Upstream provides automatic classification with immutable per-run observations and catalog-backed tier proposals.
- **Rollback:** Disable the workspace switch, then revert the delivery and usage observers and their runpreset helpers; existing context keys can remain inert.
- **Upstream checked:** ca60971893014b5a04d495e6cbbe22f2efa4b4c9 2026-12-30; nearest: https://github.com/multica-ai/multica/pull/12845; lacks: deterministic automatic choice by difficulty and quota.
