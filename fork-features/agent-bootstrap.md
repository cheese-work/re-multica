### agent-bootstrap · Run a local agent configuration plugin

- **Status:** planned
- **Verdict:** plugin-agent-bootstrap
- **PR:** —
- **Gap:** The CLI has no entry point for checking, applying, or undoing a shared machine-local agent configuration.
- **Reproduce:** Run `multica bootstrap --help`. Upstream reports an unknown command.
- **Scope:** `multica bootstrap [--check | --undo] [--force]` runs the locally installed `multica-agent-bootstrap` executable on PATH and returns its exit code. `--check` rejects `--force`. The configuration maintainer supplies the plugin, which owns source verification and file operations. The CLI permits this command in human-owned local contexts.
- **Retire when:** Upstream can check, apply and undo machine-local agent configuration through an equivalent entry point.
- **Rollback:** Run `multica bootstrap --undo` to restore saved local files, then revert the CLI change. The plugin can also perform the undo directly.
- **Upstream checked:** 80fa782cd8c4d14ee335f4f1fb681e132df3c907 2026-12-29; nearest: https://github.com/multica-ai/multica/issues/3035; lacks: a command to check, apply, and undo machine-local agent configuration.
