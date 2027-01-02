### main-ci-incidents · Track failed main CI gates through recovery

- **Status:** delivered
- **Verdict:** public
- **PR:** #796
- **Gap:** A failed main push can block every pull request borrowing its gates. A later deferred run can look green without validating either gate.
- **Reproduce:** Replay a completed red main push and its rerun, followed by a deferred run and an exact-head green run.
- **Scope:** The existing signed GitHub webhook and the repair issue in the existing incident project.
- **Retire when:** The fork no longer borrows main CI or its CI watcher covers failure and validated recovery.
- **Rollback:** Revert the server change. Keep the existing alert enabled until both live webhook paths have been verified.
- **Upstream checked:** 4949b2d13944a627c9266429130cd4171c70f4ab 2027-01-02; nearest: none (searched: main CI failure, main CI repair, workflow_run incident, urgent CI failure); lacks: deterministic repair issues for a fork's red main gate
