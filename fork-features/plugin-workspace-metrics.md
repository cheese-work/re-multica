### plugin-workspace-metrics · Workspace plugin pages can render metrics

- **Status:** planned
- **Verdict:** public
- **PR:** —
- **Gap:** Plugin surfaces mount in issue panels or modals. The browser bridge cannot read named workspace metrics.
- **Reproduce:** Publish a bundle that declares a `workspace_page` surface with `metrics:read`. The contract refuses both values.
- **Scope:** `apps/web/app/[workspaceSlug]/(dashboard)/plugins/`, the existing plugin surface host, and a viewer-authorized named metrics endpoint over the browser bridge.
- **Retire when:** Upstream offers workspace plugin pages and named metric queries bound to the signed-in viewer.
- **Rollback:** Revert the PR. No migration.
- **Upstream checked:** 03bb86c6b44d21cebb2776e892f5b06ede57f16e 2026-12-28; nearest: [custom page proposal](https://github.com/multica-ai/multica/issues/6723) and [plugin issue panels](https://github.com/multica-ai/multica/blob/03bb86c6b44d21cebb2776e892f5b06ede57f16e/packages/views/plugins/plugin-panel-section.tsx); lacks: workspace plugin surface and named metrics scope.
