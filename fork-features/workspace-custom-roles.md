### workspace-custom-roles · Store workspace custom roles

- **Status:** planned
- **Verdict:** public
- **PR:** —
- **Gap:** Workspace membership stores a built-in role. The workspace schema has no table for named sets of capabilities.
- **Reproduce:** Inspect a migrated database for `workspace_custom_role` and `member.custom_role_id`. The migration regression test checks both.
- **Retire when:** Upstream provides workspace-scoped storage for named capability sets and a membership association.
- **Rollback:** Before application writers are enabled, roll back the migration to remove the empty role table and nullable column.
- **Upstream checked:** 76d2270fff8aec6dad25a16de01200a8ca97b278 2026-12-30; nearest: https://github.com/multica-ai/multica/issues/7414; lacks: workspace-scoped custom role storage and assignment.
