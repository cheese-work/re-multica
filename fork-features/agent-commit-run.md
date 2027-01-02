### agent-commit-run · Record the run on agent commits

- **Status:** planned
- **Verdict:** public
- **PR:** —
- **Gap:** Git credits the agent or the triggerer, but that identity does not identify the run that created the commit.
- **Reproduce:** In a daemon checkout with co-author credits disabled, create a commit, merge, and amend during a run. Check `git log --format=%B` for the `Multica-Run` trailer.
- **Retire when:** Upstream records equivalent run attribution on managed commits, including merges and amends, and respects destination-specific exclusions.
- **Rollback:** Revert the daemon change. Future commits stop receiving the trailer after the daemon refreshes its hooks. Existing commit history is preserved.
- **Upstream checked:** 4949b2d13944a627c9266429130cd4171c70f4ab 2027-01-02; nearest: https://github.com/multica-ai/multica/pull/13276; lacks: a commit trailer that records the agent run.
