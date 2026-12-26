### whole-test-suite-hook · Refuse duplicate whole test suites in task runs

- **Status:** delivered
- **Verdict:** public
- **PR:** #242, #250, #284
- **Gap:** Agent task runs can repeat whole test suites that CI already runs.
- **Reproduce:** Without the patch, `TestCIWaitHookWholeSuites` allows broad Go and JavaScript test commands instead of denying the tool call.
- **Scope:** The existing `ci-wait-hook` refuses `go test ./...` and `go test ./internal/handler` without `-run`, and untargeted `vitest run`, `bun run test`, `pnpm test` and `npm test`. Timeout wrappers are unwrapped using the shared command parser. File or name selections, Go compile-only and test-list calls pass. Prefix the same command with `MULTICA_ALLOW_WHOLE_SUITE=1` only for repositories whose CI runs no tests; the exception stays visible in the command transcript and does not carry across command separators. Comments, quoted prose and heredoc data are ignored; unreadable commands pass. Interactive sessions stay unchanged. Claude Code receives this PreToolUse guard in task settings. Codex receives an inline PreToolUse guard in its isolated task home, with trust for that exact declaration only (hash validated on Codex 0.177.4). User hook groups and their trust retain their existing indices, and system configuration is unchanged. If the guard cannot be appended, including `hooks = {}` or `[hooks] PreToolUse = []`, task setup logs a warning and continues without the guard. A later compatible configuration retries installation. No trust bypass or watchdog change is used; changes to Codex hash normalization require revalidation.
- **Retire when:** Upstream provides an equivalent per-call test-suite guard for managed task runs.
- **Rollback:** Revert the suite matcher, hook call and Codex task-home guard installation; new task homes regenerate their configuration. No data migration is needed.
- **Upstream checked:** 62f5ebd493922ad107841ee5450c149d7f3d009a 2026-12-26; nearest: none (searched: PreToolUse, test-suite, command guards); lacks: a per-call whole-suite test guard.
