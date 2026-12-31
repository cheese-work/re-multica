### repo-project · Open or create a project from a GitHub repository

- **Status:** planned
- **Verdict:** public
- **PR:** —
- **Gap:** Selecting a repository in the manual dialog requires re-entering the name and can create duplicates on retry.
- **Reproduce:** Open workspace repositories and try to start a project from a listed repository.
- **Retire when:** Upstream resolves visible projects from a repository and reconciles repeated creates and checkout status.
- **Rollback:** Revert the web and server change together. No schema migration.
- **Upstream checked:** b0b6039e0738b6cc182273c4e8082a1c2f81d5a7 2026-12-30; nearest: none (searched: create project from repo, repository projects); lacks: creation from a listed repository with retry reconciliation
