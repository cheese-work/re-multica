### dashboard-cards · Agent-written cards on a pinned workspace dashboard page

- **Status:** delivered
- **Verdict:** public
- **PR:** #235
- **Gap:** The Analytics page shows fixed usage and error views. A workspace cannot keep its own cards of stored metrics or connector data there, or pin that page to the sidebar.
- **Reproduce:** At the pin, there is no `multica dashboard` command, `PUT /api/dashboard/page` does not exist, and `server/internal/handler/dashboard_page_test.go` fails without the patch.
- **Scope:** An agent writes a small subset of A2UI Express, compiled by `server/internal/a2uiexpress`. The server compiles it, checks it and stores A2UI JSON. Cards are Number, Line, Bar, Table or Status, bound to a closed list of named queries; no SQL or HTML. Connector queries are readable by human owners and admins only, as on the metrics endpoint. One workspace page, shown as the Cards tab of Analytics, with a `dashboard` pin type. `metric_point` gains `updated_at` so values show their age.
- **Retire when:** Upstream ships dashboard pages that agents can write and members can pin.
- **Rollback:** Revert the PR; the migration's down file drops the table and column and removes dashboard pins.
- **Upstream checked:** 62f5ebd493922ad107841ee5450c149d7f3d009a 2026-12-26; nearest: https://github.com/multica-ai/multica/issues/4707; lacks: pinned dashboard pages with cards bound to named queries
