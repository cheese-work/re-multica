### agent-guards · Refuse bad agent pull requests and waits before they run

- **Status:** delivered
- **Verdict:** public
- **PR:** #46
- **Related PRs:** #66, #68, #72. Pre-tool CI wait refusal, runtime shims, polling watchdog and timeout checkpoint.
- **Gap:** Nothing stops an agent from opening a pull request with a title or close-intent line that the repository rejects, opening it in the upstream instead of the fork, leaking workspace identifiers into a public repository, or polling CI from a shell loop until the run ends.
- **Reproduce:** At the pin, `server/internal/prtitle`, `server/internal/upstreampr`, `server/internal/repoleak` and `server/internal/ciguard` do not exist, so their tests fail to build.
- **Scope:** `server/internal/prtitle`, `server/internal/upstreampr`, `server/internal/repoleak`, `server/internal/ciguard`, the `gh-guard` command and the daemon hooks that install them. Later: #63, #74. RC-971: `ciguard.CheckAppleSim` refuses fetching, installing or starting `simbox`/`x86sim` from the Linux hook, and `uv sync`/`uv run`/`pip install .` in a checkout whose `pyproject.toml` carries either name (Apple licence).
- **Retire when:** Upstream refuses the same pull requests and polling commands inside a run, and the same tests pass against it.
- **Rollback:** Revert the PRs. No schema change.
- **App scope (RC-1273, RC-1281)** Set the daemon's MULTICA_APP_SCOPE_ORG to the GitHub organization. Set MULTICA_APP_SCOPE_SOURCE on the Multica server to the version-1 policy's GitHub contents endpoint (repos/OWNER/REPO/contents/PATH?ref=main). The policy repository must be in the workspace repository list and covered by its GitHub App installation. The server reads the policy with a repository-scoped, read-only installation token and gives the guard the policy document. Coded app repos use exact, case-insensitive repository names. An unavailable policy refuses a scoped operation.
- **Exceptions:** The policy owner records an authorized, newer order in app_scope_exceptions with repository (owner/name) and issue_id (the issue UUID). The exception applies only to that pair; it does not add a reporting entitlement.
- **Replay:** From server/, run go test ./cmd/multica -run 'Test(CIWaitHookAppScope|ManagedGHAppScope)'. The policy covers Git pushes seen by the existing shell hooks and gh pr merge plus REST and GraphQL PR merges through the managed gh boundary. GraphQL merge inputs that cannot be resolved require gh pr merge. Runtime configuration and live replay are separate.
- **Draft reservations:** `server/internal/draftcapacity` holds project-scoped draft reservations in PostgreSQL and reconciles retries against GitHub observations. Replay `TestConcurrentDraftAdmission` with the disposable PostgreSQL test database. A rollout using these reservations rolls back the calling code before removing the reservation table.
- **Upstream checked:** 17d5a6c3ee0fe2e94914dfb82c2e335e510fedcc 2027-01-02; nearest: https://github.com/multica-ai/multica/issues/10486; lacks: canonical app-scope enforcement on agent pushes and merges, and project-scoped draft reservations
