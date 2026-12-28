### cli-comment-readability · Warn about readability when agents post comments

- **Status:** planned
- **Verdict:** public
- **PR:** —
- **Gap:** Agent comment posting does not run the installed writing check or count whether it ran.
- **Reproduce:** In an agent run with the writing skill installed, post a single 30-word sentence with `multica issue comment add --content-file draft.md --output json`. Check for a writing warning on stderr, the original JSON receipt on stdout and one saved comment. The task log reports the number of comments posted and checked.
- **Retire when:** Upstream can run the installed writing check at comment submission and report its coverage.
- **Rollback:** Revert the change to stop the warnings and coverage counters.
- **Upstream checked:** 03bb86c6b44d21cebb2776e892f5b06ede57f16e 2026-12-28; nearest: https://github.com/multica-ai/multica/pull/7852; lacks: a nonblocking CLI warning using the installed writing skill.
