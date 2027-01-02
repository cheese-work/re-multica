### repo-checkout-status · Check a project repository from Overview

- **Status:** delivered
- **Verdict:** public
- **PR:** #665
- **Gap:** An attached GitHub URL does not verify workspace registration or GitHub App read access.
- **Reproduce:** Open a project whose repository has yet to be imported in workspace settings.
- **Overview layout:** The [approved PWA frame](https://github.com/cheese-work/re-multica/blob/main/design/rc-27/approved/NzBh0X1_Nw.html) gives the full repository name its own line and shows no Default branch chip. RC-1527 retains the upstream chip below the name on narrow screens so the name can remain visible.
- **Retire when:** Upstream can check a repository and retry the missing step on the same project.
- **Rollback:** Revert the web and read endpoint together. No schema changes.
- **Upstream checked:** b0b6039e0738b6cc182273c4e8082a1c2f81d5a7 2026-12-30; nearest: none (searched: create project from repo, repository projects); lacks: verification of checkout prerequisites from the project overview
