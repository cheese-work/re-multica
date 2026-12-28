### hermes-mcp-guard · Stop a Hermes run whose managed MCP servers fail to load

- **Status:** delivered
- **Verdict:** public
- **PR:** #59
- **Gap:** When a managed MCP server fails to load, Hermes continues without its tools and the run reports success.
- **Reproduce:** At the pin, `server/pkg/agent/hermes_mcp_guard.go` does not exist and its tests fail to build.
- **Retry:** Connection/discovery outages use the existing bounded cooldown in fresh sessions (RC-904).
- **Scope:** `server/pkg/agent/hermes_mcp_guard.go`, opt-in per agent through `HERMES_MCP_LOAD_GUARD`.
- **Retire when:** Upstream or Hermes fails a run whose managed MCP servers did not load.
- **Rollback:** Unset `HERMES_MCP_LOAD_GUARD`, or revert the PR. No schema change.
- **Upstream checked:** 8398936ae8ac2a9bde52dd9bb63392debbb6ec19 2026-12-26; nearest: none (searched: hermes MCP servers failed to load, MCP load guard); lacks: any check that the managed MCP servers loaded
