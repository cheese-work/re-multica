### mcp-list-runs · MCP `list_runs` lists the runs of an issue or agent with token usage

- **Status:** delivered
- **Verdict:** public
- **PR:** #99
- **Gap:** The public MCP server has no tool that reads agent runs, so a client cannot see whether a run finished, why it failed or what it used.
- **Reproduce:** Call `tools/list` with a read-only MCP token. No tool returns runs, and `TestPublicMCPListRuns` in `server/cmd/server/public_mcp_runs_test.go` fails without the patch.
- **Scope:** Read only, over the existing issue and agent run lists and their access checks. It returns run and agent ids, status, times, the failure reason code and token counts per provider and model, and no output, error text, prompt or path.
- **Retire when:** Upstream's MCP server lists runs by issue and by agent with status, failure reason and the four token counts, and the access cases of the same test pass on it.
- **Rollback:** Revert the PR. It adds one tool and two read routes to the in-process MCP router, with no schema, REST or CLI change.
