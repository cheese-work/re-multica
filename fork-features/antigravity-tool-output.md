### antigravity-tool-output · Bound large command, web search and MCP output in Antigravity runs

- **Status:** delivered
- **Verdict:** public
- **PR:** #117
- **Gap:** `tool-output-spool` covers the runtime's own tools only in Claude Code. An Antigravity command result enters the model context whole.
- **Reproduce:** With `tool-output-spool` only, `TestAntigravitySupplementDeliversThroughHookRelay` in `server/pkg/agent` fails: the managed hooks file has no `PostToolUse` entry.
- **Scope:** The managed `.agents/hooks.json` that carries steering also runs `multica tool-spool-hook` after command, background task, web search and MCP tools. File reads are left whole. It needs `agy` 1.5.22 or later and has the limits of steering: no Windows, no user directory, and no working directory with its own hooks file.
- **Retire when:** Upstream or `agy` bounds and redacts large tool results before model delivery, with a range read.
- **Rollback:** Revert the PR. A leftover hooks file of the newer shape is then treated as the user's own, so that working directory gets no steering until the file is deleted.
