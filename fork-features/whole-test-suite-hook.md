### whole-test-suite-hook · Refuse duplicate whole test suites in task runs

- **Status:** delivered
- **Verdict:** public
- **PR:** #242
- **Gap:** Agent task runs can repeat whole test suites that CI already runs.
- **Reproduce:** Without the patch, `TestCIWaitHookWholeSuites` allows broad Go and JavaScript test commands instead of denying the tool call.
- **Scope:** The existing Claude Code `ci-wait-hook` refuses `go test ./...` and `go test ./internal/handler` without `-run`, and untargeted `vitest run`, `bun run test`, `pnpm test` and `npm test`. Timeout wrappers are unwrapped using the shared command parser. File or name selections, Go compile-only and test-list calls pass. Prefix the same command with `MULTICA_ALLOW_WHOLE_SUITE=1` only for repositories whose CI runs no tests; the exception stays visible in the command transcript and does not carry across command separators. Comments, quoted prose and heredoc data are ignored; unreadable commands pass. Interactive sessions stay unchanged. Codex is not covered: its current task-home hook path inherits user hooks by opt-in and preserves their trust, but installs no managed pre-command guard. Installing one safely requires a separate trust/configuration mechanism; this patch does not bypass trust or change the watchdog.
- **Retire when:** Upstream provides an equivalent per-call test-suite guard for managed task runs.
- **Rollback:** Revert the hook call and the new suite matcher and tests; no data migration or configuration cleanup is needed.
- **Upstream checked:** 62f5ebd493922ad107841ee5450c149d7f3d009a 2026-12-26; nearest: none (searched: PreToolUse, test-suite, command guards); lacks: a per-call whole-suite test guard.
