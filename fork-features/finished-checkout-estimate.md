### finished-checkout-estimate · Measure checkout retention at run completion

- **Status:** delivered
- **Verdict:** public
- **PR:** #719
- **Gap:** The daemon's quota and periodic sweeps do not measure checkout retention when an individual managed run completes.
- **Reproduce:** End a managed run with a clean standalone clone whose history is reachable from its configured GitHub origin. Look for the before, candidate and projected retained logical byte counts in the task log.
- **Retire when:** Upstream records comparable read-only checkout estimates at run completion.
- **Rollback:** Set the daemon's `MULTICA_GC_FINISHED_CHECKOUTS` option to `off` or revert the PR.
- **Upstream checked:** 88c2c27dfcafa429ed3a039a801a4921a18b630f 2026-12-31; nearest: https://github.com/multica-ai/multica/pull/6273; lacks: a run-end checkout retention estimate backed by live origin history.
