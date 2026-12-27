### component-map · Draw and check component maps kept in the knowledge base

- **Status:** delivered
- **Verdict:** public
- **PR:** #165
- **Gap:** The knowledge base renders Mermaid, but nothing ties a drawn diagram to a list of components. Ids collide, edges point to parts that no longer exist, and a hand-drawn box keeps its old state.
- **Reproduce:** At the pin the script does not exist, and `scripts/component-map.test.mjs` fails.
- **Scope:** `scripts/component-map.mjs` and its test. It reads a component table and an edge table from Markdown, generates the Mermaid block and reports duplicate ids, edges to missing components and a diagram that differs from its tables. A document whose code fences or tables do not parse in full is reported and never rewritten. With `--docs` it works on the workspace knowledge base through the CLI. No server, database or interface change.
- **Retire when:** Upstream ships component maps with stable ids and a drift check.
- **Rollback:** Delete the script and its test. The documents stay readable Markdown.
