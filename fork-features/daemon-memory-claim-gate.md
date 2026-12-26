### daemon-memory-claim-gate · Stop claiming tasks while host memory is low

- **Status:** planned
- **Verdict:** public
- **PR:** #192
- **Gap:** The daemon claims up to its task limit whatever memory is left. All tasks share its service cgroup, so an OOM killer acting on it ends every run at once.
- **Reproduce:** On Linux, run the daemon with little available memory and a queued task; upstream claims it.
- **Retire when:** upstream limits intake by available memory, or isolates each task's memory from the daemon.
- **Rollback:** set `MULTICA_DAEMON_MIN_FREE_MEMORY=0`, or revert the commit.
