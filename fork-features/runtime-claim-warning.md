### runtime-claim-warning · Explain why a daemon stops taking new work

- **Status:** delivered
- **Verdict:** public
- **PR:** RC-1425
- **Gap:** An online daemon can report pressure while appearing available in the web app.
- **Reproduce:** Queue a run for a daemon reporting low disk space with an otherwise free slot.
- **Retire when:** Upstream explains claim holds in Runtimes and queued run views and clears the workspace warning on recovery.
- **Rollback:** Revert the PR. Older servers ignore the additive heartbeat field.
- **Upstream checked:** 264c011402a2d007537af498402fdd416c86d8a8 2026-12-31; nearest: https://github.com/multica-ai/multica/pull/11852; lacks: memory and update holds and shared queued-run and workspace explanations.
