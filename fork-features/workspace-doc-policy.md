### workspace-doc-policy · Check shared document titles and placement

- **Status:** planned
- **Verdict:** private-config
- **PR:** —
- **Gap:** The general title limit allows numbered headings and root pages.
- **Reproduce:** As an agent create a workspace document titled `1. README` outside a folder.
- **Retire when:** Upstream supports workspace-specific agent title and folder policies and change-only diagnostics.
- **Rollback:** Unset `MULTICA_DOC_POLICY_WORKSPACE` and disable the daily job. No migration or data repair.
- **Upstream checked:** f49c6daa93f158e65c60e33bbc78bda13a92be9d 2026-12-30; nearest: https://github.com/multica-ai/multica/blob/f49c6daa93f158e65c60e33bbc78bda13a92be9d/server/internal/handler/doc.go; lacks: workspace agent naming rules and folder enforcement.

Run `python3 scripts/docs_lint.py --daily STATE --issue ISSUE` once daily on Linux with a persistent CLI profile and an absolute MULTICA_CLI_PATH. Use a dedicated private directory and a single state file. Reports contain counts only. A read failure posts an unavailable result once. A failed post leaves the prior digest for retry. Exit 1 indicates blocking findings and exit 2 indicates an operational error. After seven days without false alarms, the operator may set the server variable to the workspace UUID. Observation never changes that setting.
