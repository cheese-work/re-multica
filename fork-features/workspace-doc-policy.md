### workspace-doc-policy · Check shared document titles and placement

- **Status:** delivered
- **Verdict:** private-config
- **PR:** #676
- **Gap:** The general title limit allows numbered headings and root pages.
- **Reproduce:** As an agent create a workspace document titled `1. README` outside a folder.
- **Retire when:** Upstream supports workspace-specific agent title and folder policies and change-only diagnostics.
- **Rollback:** Unset `MULTICA_DOC_POLICY_WORKSPACE` and disable the daily job. Keep execution history for restart continuity.
- **Upstream checked:** 0acdd106fb2df09f2b37cbeab3437206932f2239 2027-01-02; nearest: https://github.com/multica-ai/multica/blob/0acdd106fb2df09f2b37cbeab3437206932f2239/apps/docs/content/docs/autopilots.mdx; lacks: a model-free workspace Docs scan with change-only issue reports.

The server observation job uses the shared rules in `server/internal/doclint/` and is off by default. To opt in, set these variables on every server replica.

- `MULTICA_DOCS_LINT_WORKSPACE` is the workspace UUID.
- `MULTICA_DOCS_LINT_ISSUE` is the report issue UUID in that workspace.
- `MULTICA_DOCS_LINT_SEED` is the SHA-256 digest from the first observation.
- `MULTICA_DOCS_LINT_EXEMPT_ROOTS` is an optional JSON array of workspace root folder titles exempt from the inbound-link warning. Use titles without legacy 6. or 7. prefixes.

Check `sys_cron_executions` for job `workspace_docs_lint` and the issue UUID as `scope_id`. The daily plan is at 01:00 UTC (08:00 ICT). Compare `started_at` with `plan_time` to distinguish an on-time run from catch-up later the same day. The result records `available`, per-rule counts and the digest. A value of zero in `rows_affected` on a successful execution means the report stayed the same. A changed result writes a system comment visible when the issue is loaded. An unavailable observation is distinct from a successful scan with no findings.

Unset both workspace and issue variables and restart all server replicas to disable observation. Verify that no row appears for the next daily plan. After seven days without false alarms, the operator may separately enable the write policy with `MULTICA_DOC_POLICY_WORKSPACE`. Observation never changes that setting.
