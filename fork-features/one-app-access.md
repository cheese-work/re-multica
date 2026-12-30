### one-app-access · Read the access map for a private project

- **Status:** planned
- **Verdict:** public
- **PR:** —
- **Gap:** The private project APIs list people and sources separately and do not provide a read-only access preview for another person.
- **Reproduce:** Run `TestProjectAccessMapKeepsOtherRoomsAbsent` against disposable PostgreSQL. It checks the project view, an in-room preview, and removal of access.
- **Scope:** Project membership and configured GitHub repository and local-directory resources. The preview is limited to the rooms shared by the viewer and selected person.
- **Retire when:** Upstream provides a project-scoped access map and a preview bound to both people's access.
- **Rollback:** Revert the implementation PR to remove the read-only route.
- **Upstream checked:** ca60971893014b5a04d495e6cbbe22f2efa4b4c9 2026-12-30; nearest: none (searched: project access map, view as person); lacks: a project access map with a read-only preview.
