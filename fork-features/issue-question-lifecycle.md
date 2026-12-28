### issue-question-lifecycle · Close and reopen question cards with their issue

- **Status:** delivered
- **Verdict:** public
- **PR:** #348
- **Gap:** Terminal issue status writes leave open question cards waiting indefinitely.
- **Reproduce:** Ask an agent question, then mark its issue done or cancelled; the card remains open.
- **Retire when:** Upstream closes open questions transactionally with every issue closure and restores only automatic closures on reopen.
- **Rollback:** Revert the lifecycle hook and shared functions; no existing rows are rewritten by the migration.
- **Upstream checked:** 4ada32f48c68ade51787a39dc03ab0cafe824717 2026-12-27; nearest: https://github.com/multica-ai/multica/pull/13108; lacks: lifecycle handling (prompt-only change). Searched main, open question PRs, issue titles and closed-issue question reports.
