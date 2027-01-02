### job-role-directory · Give agent runs a workspace job-role directory

- **Status:** planned
- **Verdict:** public
- **PR:** —
- **Gap:** Workspace membership roles govern access. Squad role descriptions only brief their squad. Workspaces need an ordered directory of people and backups for job roles.
- **Reproduce:** Run `multica role list` and `multica role resolve <key> ask` in the workspace.
- **Retire when:** Upstream supports a workspace job-role directory with ordered holders, backups and read-only resolution.
- **Rollback:** Set `FF_JOB_ROLE_DIRECTORY=false` to stop including the directory in later run briefs.
- **Upstream checked:** e1845ed528e6be6b9b3efdb54d1d3096c851ef2e 2026-12-29; nearest: https://github.com/multica-ai/multica/pull/11661; lacks: workspace job-role assignments and resolution.
