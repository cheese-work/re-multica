### dashboard-cards · Agent-written cards on a workspace page

- **Status:** delivered
- **Verdict:** plugin-dashboard
- **PR:** #235
- **Gap:** Workspaces need their own cards built from stored maker metrics and connector quota pace.
- **Reproduce:** Enable Plugins v1 on a local server. Build the bundle from the repository root with `pnpm exec esbuild packages/dashboard-plugin/dashboard.tsx --bundle --minify --jsx=automatic --alias:@multica/plugin-sdk=./packages/plugin-sdk/index.ts --outfile=dashboard.js`. Zip the output and `packages/dashboard-plugin/multica.plugin.json` at the archive root, then publish and install with `metrics:read` in Workspace Settings → Plugins. Save a spec with `multica dashboard set --file page.a2ui` and follow the Dashboard cards link in the installation.
- **Scope:** `packages/dashboard-plugin` renders Number, Line, Bar, Table and Status. `server/internal/a2uiexpress` compiles a closed set of named queries. The workspace-scoped host route saves a separately identified spec. The plugin reads the spec and records through the viewer-authorized metrics bridge.
- **Retire when:** Upstream supports saved dashboard specs and viewer-scoped named queries. Remove the fork compiler, routes and renderer as each upstream counterpart lands.
- **Rollback:** Disable the plugin and revert the PR. Keep the additive database objects if saved specs must survive rollback.
- **Upstream checked:** 0f0ac1417b6e08a43f628ac181e77017b3e4e414 2026-12-28; nearest: https://github.com/multica-ai/multica/commit/9bde436a0fe731b5b986c3a7e1ed7e89c37f042e; lacks: agent-authored saved A2UI dashboards backed by named metric queries
