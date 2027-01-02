### workspace-context-proposal · File Agent context proposals on issues

- **Status:** delivered
- **Verdict:** public
- **PR:** #728
- **Gap:** Workspace context can be edited in Settings. A workspace owner token needs a way to file a proposed edit for review on an issue.
- **Reproduce:** With a workspace-bound MCP write token for a workspace owner, call `propose_agent_context` with an issue, context and reason. Follow the returned card link in an owner session to review and decline the proposal.
- **Retire when:** Upstream supports issue-sourced Agent context filing, an owner-only preview and a decline action.
- **Rollback:** Revert the application changes. Existing proposals remain stored during an application rollback.
- **Upstream checked:** 88c2c27dfcafa429ed3a039a801a4921a18b630f 2027-01-01; nearest: https://github.com/multica-ai/multica/blob/88c2c27dfcafa429ed3a039a801a4921a18b630f/apps/docs/content/docs/workspaces.mdx; lacks: issue-sourced owner-token context proposals and an owner review card.
