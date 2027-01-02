### external-run-isolation · Hold external runs before credential delivery

- **Status:** planned
- **Verdict:** public
- **PR:** —
- **Gap:** Daemon claim delivery has no policy for tasks that require verified runtime isolation.
- **Reproduce:** Run `TestClaimExternalRunRequiresVerifiedIsolation` with the external-run policy enabled. A task for a connected agent and a task descended from external input must be refused before token persistence; an internal task can still be delivered.
- **Retire when:** Upstream enforces verified runtime isolation at claim delivery for externally reachable agents and descendants of external runs.
- **Rollback:** Pause external triggers before reverting the patch, then verify a normal internal run.
- **Upstream checked:** 03bb86c6b44d21cebb2776e892f5b06ede57f16e 2026-12-28; nearest: https://github.com/multica-ai/multica/issues/12124; lacks: claim-time isolation requirements and refusal for externally reachable agents.
