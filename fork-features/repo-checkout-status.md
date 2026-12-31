### repo-checkout-status · Check a project repository from Overview

- **Status:** planned
- **Verdict:** public
- **PR:** —
- **Gap:** An attached GitHub URL does not verify workspace registration or GitHub App read access.
- **Reproduce:** Open a project whose repository has yet to be imported in workspace settings.
- **Retire when:** Upstream can check a repository and retry the missing step on the same project.
- **Rollback:** Revert the web and read endpoint together. No schema changes.
- **Upstream checked:** b0b6039e0738b6cc182273c4e8082a1c2f81d5a7 2026-12-30; nearest: none (searched: create project from repo, repository projects); lacks: verification of checkout prerequisites from the project overview
