### pull-requests · Track linked PRs across visible projects

- **Status:** delivered
- **Verdict:** public
- **PR:** #438
- **Approved design:** [RC-891 Work and Pull requests](https://doop.design/c/JQmO0HcJLF/proto?frame=enqlPvLHWN) places a Pull requests row in Views, above Projects.
- **Gap:** Issue PR cards surface their own links. A workspace view needs to combine PRs across visible projects and show merge queue removals and reasons.
- **Reproduce:** Link pull requests to issues in two visible projects. Open Work → Pull requests, filter by project and open a PR removed from the merge queue. The workspace route is in `apps/web/app/[workspaceSlug]/(dashboard)/pull-requests` and the view is in `packages/views/pull-requests`.
- **Retire when:** Upstream offers a workspace view of linked PRs with project visibility, current review and CI status, and merge queue state and reasons.
- **Rollback:** Revert #438. The additive nullable database columns can remain.
- **Upstream checked:** c6bebc6295bd87cf0c08e106092b2b346f62c4f2 2026-12-28; nearest: https://github.com/multica-ai/multica/issues/11856; lacks: a workspace-wide linked PR list and merge queue state.
