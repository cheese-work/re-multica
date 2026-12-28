### issue-project-placement · Require intentional issue placement from machine callers

- **Status:** delivered
- **Verdict:** public
- **PR:** #248
- **Related PRs:** #190 added the earlier agent-run CLI placement guard.
- **Gap:** The agent CLI guard does not cover token callers outside agent runs. Repository mentions do not show when no project has that resource.
- **Reproduce:** POST an issue using a token without project_id or parent_issue_id; run issue create with an unattached repository in its description.
- **Scope:** Issue HTTP creation and CLI repository warnings. Explicit null placement, human web, parent inheritance, autopilot and quick-create remain supported.
- **Retire when:** Upstream rejects implicit unplaced machine issues and warns about unattached repositories with the same controls.
- **Rollback:** Revert this PR; no migration.
- **Upstream checked:** 62f5ebd493922ad107841ee5450c149d7f3d009a 2026-12-26; nearest: none (searched: issue project required, token placement); lacks: server-side placement admission and CLI repository project warning
