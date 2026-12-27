### daemon-git-guard · Keep a run from steering the Git the daemon starts

- **Status:** delivered
- **Verdict:** public
- **PR:** #319
- **Gap:** The daemon starts Git in checkouts an agent run can write, and Git takes programs and paths from files in there.
- **Reproduce:** `TestCheckoutIgnoresPlantedConfig`, `TestCheckoutRefusesPlantedGitFile` and `TestCheckoutDoesNotWriteThroughPlantedLinks` fail without the patch.
- **Scope:** `server/internal/daemon/gitguard/`, its use in `repocache`, `execenv`, `worktreemat` and GC, and `TestDaemonStartsGitThroughGitguard`, which fails when daemon code starts Git in a new place without it.
- **Retire when:** Upstream runs checkout Git inside the sandbox or ships an equivalent guard.
- **Rollback:** Revert the change; no stored data or setting depends on it.
- **Upstream checked:** 568ef1a0b7d0eee26f6221e893c09ad3d9004760 2026-12-27; nearest: none (searched: fsmonitor, core.hooksPath, config.worktree, GIT_COMMON_DIR, git sandbox); lacks: any check of the Git metadata a run can write before the daemon starts Git with it.
