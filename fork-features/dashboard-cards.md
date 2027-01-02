### dashboard-cards · Workspace cards from named metrics

- **Status:** planned
- **Verdict:** plugin-dashboard
- **PR:** —
- **Gap:** An agent needs to save and display cards using the workspace's delivery and quota metrics.
- **Build:** From the repository root, run `NODE_ENV=production pnpm exec esbuild packages/dashboard-plugin/dashboard.tsx --bundle --minify --jsx=automatic --alias:@multica/plugin-sdk=./packages/plugin-sdk/index.ts --outfile=dist/dashboard/dashboard.js`. Copy `packages/dashboard-plugin/multica.plugin.json` next to the bundle and zip both files at the archive root for upload.
- **Reproduce:** Install the dashboard plugin with Metrics read access. Save an Express file with `multica dashboard set --file page.a2ui`. Open Dashboard cards from Workspace Settings → Plugins. Verify that an unrecognized query is refused and quota cards are limited to authorized viewers.
- **Scope:** `packages/dashboard-plugin` renders saved cards. `server/internal/a2uiexpress` compiles the supported card and query declarations.
- **Rollback:** Disable the dashboard plugin. Revert the implementation with the additive schema intact if saved programs need to survive.
- **Retire when:** Upstream supports saved agent-written cards with viewer-scoped named queries.
- **Upstream checked:** bf3e2d73c27cb4c2454e52c4d43ff16f57955cd9 2027-01-02; nearest: https://github.com/multica-ai/multica/commit/9bde436a0fe731b5b986c3a7e1ed7e89c37f042e; lacks: agent-authored saved dashboard cards with named metric queries.
