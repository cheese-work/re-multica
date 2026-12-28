### fresh-issue-sessions · Opt in to a fresh provider session for every issue run

- **Status:** delivered
- **Verdict:** public
- **PR:** #310
- **Related PRs:** #55. Daemon-wide idle limit for dropping a stale Codex issue session.
- **Gap:** Upstream main reuses the previous issue session and managed work directory; its opt-in issue session policy is still an open pull request.
- **Reproduce:** Set `runtime_config.issue_session_policy` to `fresh`, complete an issue run with a session and work directory, then claim another run, rerun or automatic retry. Without this patch the prior pointers are still offered.
- **Retire when:** Upstream merges [multica-ai/multica#11343](https://github.com/multica-ai/multica/pull/11343) and this fork incorporates it. Remove this port when that happens.
- **Rollback:** Remove `issue_session_policy` from the agent runtime configuration to restore default resume behavior; revert the port to remove the option entirely.
- **Upstream checked:** cb0260f685941dfa5aade2f653b6179b91c0cef9 2026-12-27; nearest: https://github.com/multica-ai/multica/pull/11343; lacks: a merged issue-only fresh-session policy. Ports head `6c1504fde0fd28e9b5f6eef613929f810ac606f4`. Also checked [#13556](https://github.com/multica-ai/multica/pull/13556) at `7043dcc5692a87447503cfc12553d7f540df87c8`, which proposes a different key, chat controls and work-directory retention. This port preserves #11343, including its tests and CLI translations.
