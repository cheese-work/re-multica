### search-tool-output · Search a saved tool output by text or pattern

- **Status:** delivered
- **Verdict:** public
- **PR:** #118
- **Gap:** `tool-output-spool` reads a saved output only by character range, so finding one line in the middle means reading page after page.
- **Reproduce:** With `tool-output-spool` only, `multica tool-output read <handle> --grep text` fails with an unknown flag.
- **Scope:** `--grep` prints numbered lines with context, literal text by default and an RE2 pattern with `--regex`. The result stays under one range read, a long line shows only the part around its match, and a search ends after 10 seconds. The preview names the command. `TestSpoolSavings` measures the characters delivered on recorded outputs.
- **Retire when:** Upstream or the runtime bounds large tool results and lets the agent search them.
- **Rollback:** Revert the PR. Saved outputs are read by range again.
