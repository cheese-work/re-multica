### live-deployment-record · Record what the host serves as a `live` deployment

- **Status:** delivered
- **Verdict:** public
- **PR:** #236
- **Gap:** The deploy workflow records only its protected environment, so nothing that waits for a `live` deployment of a commit is ever released.
- **Reproduce:** Without the patch, `node --test scripts/cd-deploy.test.mjs` fails the cases for the reported served commit and the record job.
- **Scope:** `.github/workflows/cd-deploy.yml` (`record` job) and the `served` output of `scripts/cd-deploy.mjs verify`. After a passed verify the job records the candidate; after a successful rollback that verify reads back, the restored commit. A dry run or any other failure records nothing. Only this job may write deployments, and it checks nothing out.
- **Retire when:** The project stops deploying with this workflow, or upstream ships one that records its deployments.
- **Rollback:** Revert the PR.
- **Upstream checked:** 62f5ebd493922ad107841ee5450c149d7f3d009a 2026-12-26; nearest: none (searched: deployment_status workflow, record live deployment, upstream workflow list); lacks: any deploy workflow
