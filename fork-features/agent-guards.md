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
- **Upstream checked:** 8398936ae8ac2a9bde52dd9bb63392debbb6ec19 2026-12-26; nearest: none (searched: pull request title guard, ciguard, upstream PR refusal); lacks: any check of an agent pull request or wait before it runs
