### upstream-ui-guard · Compare web UI against the imported upstream

- **Status:** planned
- **Verdict:** public
- **PR:** —
- **Gap:** Upstream sync checks identify fork paths affected by imports. They do not detect when a fork PR hides or moves upstream UI.
- **Reproduce:** Run the Upstream UI report workflow on a web UI PR. Open the attached report's index alongside its machine-readable findings.
- **Baseline:** An upstream sync branch compares against its common ancestor with the upstream default branch. The sync PR updates `e2e/fixtures/upstream-ui-baseline.json` to the exact upstream commit it merges. Replay the same capture fixture on both builds.
- **Exceptions:** Add a screen, role, accessible name and finding kind to that file only with an approved design link recorded in the feature's `fork-features/*.md` entry. Use the same link in the exception.
- **Rollout:** Report-only until five consecutive UI PRs complete without a false failure. Replay a removed upstream control and an allowed fork addition with `--enforce` before switching. A required check is a separate repository setting.
- **Retire when:** Upstream offers the same two-ref web UI inventory and layout comparison in CI.
- **Upstream checked:** 88c2c27dfcafa429ed3a039a801a4921a18b630f 2027-01-01; nearest: https://github.com/multica-ai/multica/pull/8276; lacks: role, name and layout comparison for upstream UI across builds
- **Rollback:** Revert the workflow and capture scripts together. This changes no application state.
