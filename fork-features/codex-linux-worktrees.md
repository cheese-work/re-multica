### codex-linux-worktrees · Share the Git object cache for full-access Linux Codex tasks

- **Status:** delivered
- **Verdict:** public
- **PR:** #692
- **Gap:** Upstream always gives Linux Codex a private clone, even when the task can write to the shared cache.
- **Reproduce:** In a fresh Linux Codex task with the managed full-access policy, run `multica repo checkout` and check that `.git` points to the shared cache. A restricted Codex policy should produce a standalone clone.
- **Retire when:** Upstream uses linked worktrees for Linux Codex with full filesystem access and preserves isolated checkouts for restricted sessions.
- **Rollback:** Revert the daemon checkout selection. Existing checkouts retain their layout when reused.
- **Upstream checked:** 264c011402a2d007537af498402fdd416c86d8a8 2026-12-31; nearest: https://github.com/multica-ai/multica/issues/12124; lacks: policy-aware Linux checkout selection.
