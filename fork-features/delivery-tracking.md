### delivery-tracking · Track a merged change until it is delivered

- **Status:** delivered
- **Verdict:** public
- **PR:** #61
- **Related PRs:** #83, #147, #155, #160, #280. Deployment record API, live merge holds, deployment-based acceptance and server self-observation.
- **Gap:** Upstream moves an issue when its pull request merges, but does not hand it to the next handler, wait for a deployment, close a merge that needs no follow-up, or find issues left in the merge status.
- **Reproduce:** At the pin, `server/internal/handler/delivery_reconcile.go` and `server/internal/handler/deployment.go` do not exist, and their tests fail to build.
- **Scope:** The `delivery_gate` workspace setting (off by default), deployment records and the deployed wakeup condition, `delivery.toml`, merge reconciliation, and daily delivery metrics in `scripts/metrics`. Later: #65, #92, #154, #200.
- **Retire when:** Upstream records deployments and hands a merged change on only once it is delivered, and the same tests pass against it.
- **Rollback:** Turn `delivery_gate` off, then revert the PRs. Keep the tables; run their down migrations only when no record is needed.
- **Upstream checked:** 8398936ae8ac2a9bde52dd9bb63392debbb6ec19 2026-12-26; nearest: https://github.com/multica-ai/multica/pull/12436; lacks: deployment records, a delivery gate and merge reconciliation
