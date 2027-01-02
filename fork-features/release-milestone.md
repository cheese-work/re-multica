### release-milestone · Show the target release on app issues

- **Status:** planned
- **Verdict:** public
- **PR:** —
- **Gap:** PR links show the source branch but do not track target versions on issues.
- **Reproduce:** Link two PRs targeting different release branches and filter the board by version.
- **Retire when:** Upstream ships linked release tracking and intake checks.
- **Rollback:** Revert the server and web change. Earlier versions ignore the added column and read the property as ordinary multi-select data.
- **Upstream checked:** f49c6daa93f158e65c60e33bbc78bda13a92be9d 2026-12-31; nearest: none (searched: milestone release branch, base_ref milestone); lacks: release assignment from PR bases
