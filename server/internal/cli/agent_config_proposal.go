package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/google/uuid"
)

// AgentConfigProposal is the body of POST /api/agents/{id}/config-proposals,
// shared by `multica agent propose-update` and the task-local MCP tool
// propose_agent_update so both submit the same proposal. A nil field keeps the
// current value; "" clears a text field and an empty list clears custom_args.
type AgentConfigProposal struct {
	RuntimeID     *string   `json:"runtime_id,omitempty"`
	Model         *string   `json:"model,omitempty"`
	ThinkingLevel *string   `json:"thinking_level,omitempty"`
	ServiceTier   *string   `json:"service_tier,omitempty"`
	CustomArgs    *[]string `json:"custom_args,omitempty"`
	Reason        string    `json:"reason"`
	RequestKey    string    `json:"request_key,omitempty"`
}

// ProposeAgentUpdate records a pending proposal for the agent. The server binds
// it to the calling run and its source, validates it and changes no setting.
func ProposeAgentUpdate(ctx context.Context, c *APIClient, agentID string, p AgentConfigProposal) (json.RawMessage, error) {
	id, err := uuid.Parse(strings.TrimSpace(agentID))
	if err != nil {
		return nil, errors.New("agent_id must be an agent UUID")
	}
	var out json.RawMessage
	if err := c.PostJSON(ctx, "/api/agents/"+id.String()+"/config-proposals", p, &out); err != nil {
		return nil, err
	}
	return out, nil
}

// ParseAgentConfigProposalArgs reads propose_agent_update tool arguments:
// agent_id plus the proposal fields. Unknown fields and null values are
// refused, since a null would otherwise read as "keep the current value".
func ParseAgentConfigProposalArgs(raw json.RawMessage) (string, AgentConfigProposal, error) {
	var p AgentConfigProposal
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(raw, &fields); err != nil || fields == nil {
		return "", p, errors.New("arguments must be a JSON object")
	}
	var agentID string
	if err := json.Unmarshal(fields["agent_id"], &agentID); err != nil || strings.TrimSpace(agentID) == "" {
		return "", p, errors.New("agent_id is required")
	}
	delete(fields, "agent_id")
	for name, value := range fields {
		if bytes.Equal(bytes.TrimSpace(value), []byte("null")) {
			return "", p, fmt.Errorf("%s must not be null; omit it to keep the current value", name)
		}
	}
	rest, _ := json.Marshal(fields)
	dec := json.NewDecoder(bytes.NewReader(rest))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&p); err != nil {
		return "", p, fmt.Errorf("invalid arguments: %v", err)
	}
	return agentID, p, nil
}
