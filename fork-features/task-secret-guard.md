### task-secret-guard · Refuse secret additions before commit/push

- **Status:** delivered
- **Verdict:** public
- **PR:** #325
- **Gap:** Managed command hooks previously checked CI waits but did not scan Git additions.
- **Reproduce:** `TestCIWaitHookSecretBoundary` fails before this change and denies a synthetic valid-checksum token afterward.
- **Scope:** `server/internal/ciguard/secret.go` scans staged additions before literal commits and each outgoing commit before literal pushes. Classic GitHub tokens require CRC32 validation; fine-grained token shapes and private-key headers are refused. Output contains file/line/rule metadata with secret-shaped filenames redacted. No network access, credential validation, new executable dependency or shared-home script is needed. Scan errors and the four-second total budget refuse recognized commit/push commands. Existing ten-second Codex hook declaration and its trust hash remain unchanged.
- **Retire when:** Upstream supplies equivalent daemon-owned pre-execution secret checking across supported runtimes.
- **Rollback:** Revert the scanner and its two callers; rebuild the CLI separately. Task hook declarations still point to the existing wait guard. No migration or credential change.
- **Upstream checked:** 568ef1a0b7d0eee26f6221e893c09ad3d9004760 2026-12-27; nearest: none (searched: secret, hook, PreToolUse); lacks: deterministic daemon-owned secret scanning before Git commit/push.

Coverage below describes source wiring, not an installed daemon or live provider replay.

| Runtime | Boundary and coverage | Remaining blocker |
| --- | --- | --- |
| Claude | Task `--settings` PreToolUse Bash → built-in CLI guard | Provider must honor hooks and task environment; live installation/replay separate |
| Codex | Isolated task config PreToolUse Bash → same built-in guard, independent of user hook inheritance | Existing unappendable TOML hook forms log a warning and skip the guard; older provider versions/trust normalization need live verification |
| Kimi | ACP client-owned `terminal/create`, shell and argv forms, before process creation | Provider-internal commands that bypass client terminals are outside this boundary |
| Hermes | **Unwired**: ACP transport, client terminal capability disabled | Tool notifications are observations, not a mandatory execution veto; permission requests can be session-wide |
| Antigravity | **Unwired**: print/stream adapter | No daemon-owned mandatory pre-tool interception installed |
| OpenCode | **Unwired**: JSON runner and ACP variants | Neither variant installs this hook; internal tools do not use client terminal |
| Muse | **Unwired**: serve JSON-RPC adapter | Generic request reply does not provide a mandatory command execution boundary |
| CodeBuddy, Copilot, CodeArts, DevEco, OpenClaw, Pi, OMP, Cursor, Qwen, Droid, Amp, MuseApp | **Unwired**: provider-owned execution | Adapter does not install this guard; needs a tested native hook/extension contract |
| Reasonix, DSH, Kiro, Qoder, QoderCliCN, TraeCLI, Grok, QwenPaw, MCode, Dim, Devin, ZeroClaw, ZCode | **Unwired**: ACP/custom transports | No client-owned terminal guard or mandatory command-specific veto wired in these adapters |

Registry audited: `pkg/agent/agent.go:SupportedTypes` plus `BuiltinRuntimes` (OMP). Task hook provisioning is explicitly limited to Claude/Codex in `internal/daemon/execenv/execenv.go`; only `kimi.go` enables the shared ACP terminal capability. No unwired runtime is claimed protected. Request-permission auto-approval is not a substitute for interception because providers may execute without another request after session approval.

Limitations: literal shell commands only; unhandled wrappers (`eval`, `nice`, `setsid`, `sudo -E`, `env -u`, `xargs`), command substitutions, aliases, dynamically assembled commands, external scripts, alternate Git binaries, shell redirections before the executable, and unobserved tools still need repository push protection/CI. Common `--no-edit`/`--amend`, `--no-verify`/`-n`, signing options (`-S`, `--gpg-sign`) and `-a` commits are scanned (tracked worktree against HEAD for `-a`); force/lease/no-verify pushes retain scanning, `--tags` resolves roots and scans commit history in batches, while blob/tree roots scan new blob contents (reported as `tag-object`) after subtracting objects reachable from the named remote; ref deletion adds no content. Shell short-flag groups containing `c`, including `bash -lc` and options after `-c` (`-l`, `-e`, `--`), recurse through the same scanner. Unknown commit/push options and combined Git mutations are refused with a scan-unavailable message; stage and commit in separate calls. Local remote-tracking refs determine outgoing history; no fetch or credential use occurs. Color and binary-diff attributes are overridden; remerge diffs scan new conflict resolutions while avoiding unchanged parent history. Pending merge commits intersect added findings at final path/line/rule coordinates against HEAD and every MERGE_HEAD parent; inherited parent content is not a new finding. This is defense in depth, not a sandbox or a guarantee against malicious agents.

Replay: `go test ./cmd/multica -run '^TestCIWaitHook'`, `go test ./internal/ciguard -run '^TestSecret'`, `go test ./internal/daemon/execenv -run 'TestCodexTaskGuard|TestClaudeSettingsAlwaysCarryCIWaitHook'`, and `go test ./pkg/agent -run '^TestACPManagedTerminal'` from `server/`. The built-binary test generates both provider task payloads with empty homes, extracts their command, and invokes it against a synthetic staged token. Existing config tests verify missing/incompatible config handling and recovery; no external scanner script exists to go missing.

Follow-up regression proof (RC-841): `TestCIWaitHookFollowupOptions`, `TestCIWaitHookFollowupMergeCommit`, `TestCIWaitHookFollowupTagBatch`, generated Claude/Codex hook payloads and ACP argv cover the four findings on #325. The tag test creates 1,000 commit tags without per-tag fixture processes; the unchanged scanner exhausts its four-second scan budget, while batch scanning passes. Whole-object scans remain bounded by the same budget; unusually large histories/objects can still fail closed. No runtime coverage or installation claim changes.

Rename regression proof: `TestCIWaitHookSecretRename` exercises the CLI hook before both commit and push. Git rename detection allows unchanged moves of already-published key/token content; appending a token during the move is still refused with metadata-only output. This test fails without rename detection in both staged and outgoing-history diffs.
