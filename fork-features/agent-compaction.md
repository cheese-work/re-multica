### agent-compaction · Bound Claude and Codex context at task claim

- **Status:** planned
- **Verdict:** public
- **PR:** —
- **Gap:** Empty runtime arguments lose the workspace limit. A Codex thread can retain more prompt history than the new threshold.
- **Upstream checked:** f49c6daa93f158e65c60e33bbc78bda13a92be9d 2026-12-30; nearest: https://github.com/multica-ai/multica/pull/11742; lacks: automatic limits and loop recovery for https://github.com/multica-ai/multica/issues/11652.
- **Reproduce:** Claim a task with no custom arguments. Resume a Codex rollout containing two compacted records within ten minutes.
- **Retire when:** Upstream caps both providers across runtime changes and rotates looping threads.
- **Rollback:** Revert the change. Stored arguments and session files are unchanged.
