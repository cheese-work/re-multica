### agent-report-threading · Group agent reports in an existing issue thread

- **Status:** delivered
- **Verdict:** public
- **PR:** #536
- **Gap:** A run without a triggering comment opens another top-level thread even when its report refers to an earlier hand-off.
- **Reproduce:** Start a run without a triggering comment after a PR hand-off. Post a report citing the same PR and inspect the issue timeline.
- **Retire when:** Upstream groups these reports under one unambiguous thread while preserving dispatch.
- **Rollback:** Revert the PR.
- **Upstream checked:** b6766e221e4ba58074c449d6a5c17c71470515e9 2026-12-29; nearest: https://github.com/multica-ai/multica/pull/12060; lacks: backend default parent selection for reports without a triggering comment.
