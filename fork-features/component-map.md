### component-map · Draw, check and walk component maps kept in the knowledge base

- **Status:** delivered
- **Verdict:** public
- **PR:** #165
- **Gap:** The knowledge base renders Mermaid, but nothing ties a drawn diagram to a list of components. Ids collide, edges point to parts that no longer exist, and a hand-drawn box keeps its old state.
- **Reproduce:** At the pin the script does not exist, and `scripts/component-map.test.mjs` fails.
- **Scope:** `packages/core/docs/component-map.ts` is the one reader of the two tables. `scripts/component-map.mjs` and its test use it to generate the Mermaid block and report duplicate ids, edges to missing components and a diagram that differs from its tables; a document whose code fences or tables do not parse in full is reported and never rewritten; with `--docs` it works on the workspace knowledge base through the CLI. `packages/views/component-map/` shows a map doc as a map (boxes, panel, keyboard, narrow-screen list); `packages/views/docs/components/doc-page.tsx` only mounts it with the `Map | Text` switch. Other docs open as before. No server or database change.
- **Retire when:** Upstream ships component maps with stable ids and a drift check.
- **Rollback:** Remove the mount in `doc-page.tsx`, then the two new folders, the `map` strings, the script and its test. The documents stay readable Markdown.
- **Upstream checked:** 8f1ec349fd3bc656bf82721ea9264badc3b361f8 2026-12-28; nearest: https://github.com/multica-ai/multica/blob/8f1ec349fd3bc656bf82721ea9264badc3b361f8/packages/views/editor/mermaid-viewer.tsx; lacks: component and edge table validation and navigation from the diagram back to the document rows.
