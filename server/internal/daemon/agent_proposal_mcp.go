package daemon

import (
	"context"
	"encoding/json"
	"log/slog"

	"github.com/multica-ai/multica/server/internal/cli"
)

// The task-local MCP tool propose_agent_update. It submits through the same
// cli.ProposeAgentUpdate as `multica agent propose-update`, with this run's
// task-scoped token, so a request from either origin lands on one pending
// proposal. The token is held here only for that endpoint: it is never a tool
// argument, and results and logs carry only the server's response.

const (
	agentProposalMCPServer = "multica-task"
	proposeAgentUpdateTool = "propose_agent_update"
)

var proposeAgentUpdateSchema = json.RawMessage(`{"type":"object","additionalProperties":false,"required":["agent_id","reason"],"properties":{
"agent_id":{"type":"string","description":"UUID of the agent to change."},
"runtime_id":{"type":"string","description":"Runtime to move the agent to. Omit to keep."},
"model":{"type":"string","description":"Model to use; \"\" clears it. Omit to keep."},
"thinking_level":{"type":"string","description":"Thinking level to use; \"\" clears it. Omit to keep."},
"service_tier":{"type":"string","description":"Service tier to use; \"\" clears it. Omit to keep."},
"custom_args":{"type":"array","items":{"type":"string"},"description":"Only [] (clear) is accepted. Omit to keep."},
"reason":{"type":"string","description":"Why the change is needed, at most 500 characters, no credentials."},
"request_key":{"type":"string","description":"Idempotency key; defaults to a digest of the proposal."}}}`)

// StartTaskAgentProposalMCP serves propose_agent_update for one task on its own
// loopback listener. It refuses to start without the run's task-scoped token.
// Exported so the handler tests can drive the real tool against the real endpoint.
func StartTaskAgentProposalMCP(lifetimeCtx context.Context, task Task, serverURL string, logger *slog.Logger) (json.RawMessage, *pluginHookMCPSet, error) {
	handler, _, err := newTaskAgentProposalMCPHandler(task, serverURL, logger)
	if err != nil {
		return nil, nil, err
	}
	return serveTaskLocalMCP(lifetimeCtx, handler, logger)
}

// newTaskAgentProposalMCPHandler builds the propose_agent_update handler without
// a listener, so runTask can mount it on the daemon session MCP proxy beside
// plugin hooks (upstream v0.17.1 moved task-local MCP servers there).
func newTaskAgentProposalMCPHandler(task Task, serverURL string, logger *slog.Logger) (*pluginHookMCPServer, []PluginHookTool, error) {
	token, err := taskScopedAuthToken(task)
	if err != nil {
		return nil, nil, err
	}
	client := cli.NewAPIClient(serverURL, task.WorkspaceID, token)
	client.AgentID, client.TaskID = task.AgentID, task.ID
	tools := []PluginHookTool{{HookKey: proposeAgentUpdateTool, Name: proposeAgentUpdateTool, InputSchema: proposeAgentUpdateSchema,
		Description: "Propose a runtime, model, thinking level, service tier or custom_args change to an agent for a person to review. " +
			"Bound to this run's source comment or chat message; changes no setting. Repeating it returns the saved proposal."}}
	handler, accepted := newLocalMCPHandler(agentProposalMCPServer, task.ID, tools,
		func(ctx context.Context, _, _, _ string, input json.RawMessage) (json.RawMessage, error) {
			agentID, proposal, err := cli.ParseAgentConfigProposalArgs(input)
			if err != nil {
				return nil, err
			}
			return cli.ProposeAgentUpdate(ctx, client, agentID, proposal)
		}, logger)
	return handler, accepted, nil
}
