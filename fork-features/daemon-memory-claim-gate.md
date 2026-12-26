### daemon-memory-claim-gate · Stop claiming tasks while host memory is low

- **Status:** delivered
- **Verdict:** public
- **Upstream checked:** 62f5ebd493922ad107841ee5450c149d7f3d009a 2026-12-26; nearest: https://github.com/multica-ai/multica/blob/62f5ebd493922ad107841ee5450c149d7f3d009a/server/internal/daemon/disk_pressure.go; lacks: a claim pause on low available memory, only a full disk pauses claiming
- **PR:** #192
- **Gap:** The daemon claims up to its task limit whatever memory is left. All tasks share its service cgroup, so an OOM killer acting on it ends every run at once.
- **Reproduce:** On Linux, run the daemon with little available memory and a queued task; upstream claims it.
- **Retire when:** upstream limits intake by available memory, or isolates each task's memory from the daemon.
- **Rollback:** set `MULTICA_DAEMON_MIN_FREE_MEMORY=0`, or revert the commit.
