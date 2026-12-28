### difficulty-routing-observation · Observe deterministic run difficulty

- **Status:** delivered
- **Verdict:** public
- **PR:** #354
- **Gap:** Existing presets require an explicit selection; no deterministic automatic-choice observation is kept with a task.
- **Reproduce:** Claim an issue task and inspect its context for `difficulty_routing`. For a different model with terminal usage and known prices, compare list rates on the same observed tokens. Missing evidence leaves the USD difference null.
- **Retire when:** Upstream provides automatic classification with immutable per-run observations and catalog-backed tier proposals.
- **Rollback:** Revert the delivery and usage observers and their runpreset helpers; existing context keys can remain inert.
- **Upstream checked:** 0ab6397e7bcb02bd20421d05b39d40a2ce02a88d 2026-12-28; nearest: https://github.com/multica-ai/multica/pull/12845; lacks: deterministic automatic choice by difficulty and quota.
