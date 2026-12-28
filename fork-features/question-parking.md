### question-parking · Park issues for a question and resume them when it is answered

- **Status:** delivered
- **Verdict:** public
- **PR:** #80
- **Gap:** A pending question may leave an issue looking active, and backlog can retain scheduled wakeups.
- **Reproduce:** Ask an unscoped question in a workflow with a decision status, answer the last open card and check the prior status is restored. Park a separate issue in backlog and check its user wakeups stop. See `comment_question_status_test.go`.
- **Retire when:** Upstream supports the same question wait and resume cycle and stops user wakeups on parking.
- **Rollback:** Revert the PR. Previously parked issues and disabled wakeups keep their stored state.
- **Upstream checked:** 8f1ec349fd3bc656bf82721ea9264badc3b361f8 2026-12-28; nearest: https://github.com/multica-ai/multica/pull/13157; lacks: the round trip through a configured decision status with parked-wakeup cleanup.
