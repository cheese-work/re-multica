### component-map · Draw, check and walk component maps kept in the knowledge base

- **Status:** planned
- **Verdict:** public
- **PR:** —
- **Gap:** The knowledge base renders Mermaid, but nothing ties a drawn diagram to a list of components. Ids collide, edges point to parts that no longer exist, and a hand-drawn box keeps its old state.
- **Reproduce:** At the pin the script does not exist, and `scripts/component-map.test.mjs` fails.
- **Scope:** `packages/core/docs/component-map.ts` is the one reader of the two tables. `scripts/component-map.mjs` and its test use it to generate the Mermaid block and report duplicate ids, edges to missing components and a diagram that differs from its tables; a document whose code fences or tables do not parse in full is reported and never rewritten; with `--docs` it works on the workspace knowledge base through the CLI. `packages/views/component-map/` shows a map doc as a map (boxes, panel, keyboard, narrow-screen list); `packages/core/docs/component-map-live.ts` decides what each box says about its linked issues (waits for you, stuck, moving, open count) from existing endpoints, with the filters over the map; `packages/views/docs/components/doc-page.tsx` only mounts it with the `Map | Text` switch. Other docs open as before. No server or database change.
- **Retire when:** Upstream ships component maps with stable ids and a drift check.
- **Rollback:** Remove the mount in `doc-page.tsx`, then the two new folders, the `map` strings, the script and its test. The documents stay readable Markdown.
