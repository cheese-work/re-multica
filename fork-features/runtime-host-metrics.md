### runtime-host-metrics · Monitor the host behind a runtime

- **Status:** delivered
- **Verdict:** public
- **PR:** RC-1330
- **Gap:** Runtimes shows task activity and status without host utilization.
- **Reproduce:** Sign in as a workspace owner or admin and open Runtimes with a daemon sending resource samples. Open a machine for the 1 hour, 24 hour and 7 day history.
- **Retire when:** Upstream shows scoped live and retained host samples per physical machine.
- **Rollback:** Revert the feature patch. Leave the additive table in place during app rollback.
- **Upstream checked:** 3009ae3b98dad7ff03bd28091f0e7b80029b1476 2026-12-30; nearest: https://github.com/multica-ai/multica/pull/14202; lacks: a host resource dashboard and history
