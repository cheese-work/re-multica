### restricted-tool-details-reader · Authorize selected agents to inspect restricted tool details

- **Status:** planned
- **Verdict:** public
- **PR:** —
- **Gap:** An agent cannot read restricted tool inputs and outputs when troubleshooting another run, even when acting for someone who can read them.
- **Reproduce:** Request a different agent's restricted transcript with `multica issue run-messages` from a task run.
- **Retire when:** Upstream supports per-agent delegation requiring a human originator and limited by the source audience for everyone behind the reading run.
- **Rollback:** Turn off the reader agent's permission or revert the code and leave the default-off column in place.
- **Upstream checked:** 860d3c29042f7624e6858fefc7de896264728478 2026-12-29; nearest: https://github.com/multica-ai/multica/pull/11727; lacks: opt-in delegated reads scoped to the run's human authority.
