### daemon-run-disk-budget · Reserve disk for claims and sample run folder limits

- **Status:** planned
- **Verdict:** public
- **PR:** —
- **Gap:** The daemon checks free space before taking work without accounting for what its existing runs will write. The soft GC budget applies to the entire workspaces root.
- **Reproduce:** Run the daemon's disk admission tests. With headroom for a single lease, only one of two simultaneous claims may proceed.
- **Retire when:** Upstream accounts for disk reserved by outstanding claims and supports a sampled limit for individual run folders.
- **Rollback:** Set `MULTICA_DAEMON_DISK_RESERVATION` and `MULTICA_DAEMON_RUN_FOLDER_LIMIT` to `off`, or revert the patch.
- **Upstream checked:** 394e6357c370366103cc6766943c1355532644f7 2027-01-01; nearest: https://github.com/multica-ai/multica/pull/11852; lacks: disk reservation before a claim and a limit for individual run folders.
