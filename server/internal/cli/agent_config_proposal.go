package cli

import (
	"context"
	"encoding/json"
	"errors"
)

// AgentConfigProposal is the body of POST /api/agents/{id}/config-proposals.
type AgentConfigProposal struct {
	RuntimeID     *string   `json:"runtime_id,omitempty"`
	Model         *string   `json:"model,omitempty"`
	ThinkingLevel *string   `json:"thinking_level,omitempty"`
	ServiceTier   *string   `json:"service_tier,omitempty"`
	CustomArgs    *[]string `json:"custom_args,omitempty"`
	Reason        string    `json:"reason"`
	RequestKey    string    `json:"request_key,omitempty"`
}

// ProposeAgentUpdate is not implemented yet (RC-286 red step).
func ProposeAgentUpdate(ctx context.Context, c *APIClient, agentID string, p AgentConfigProposal) (json.RawMessage, error) {
	return nil, errors.New("not implemented")
}

// ParseAgentConfigProposalArgs is not implemented yet (RC-286 red step).
func ParseAgentConfigProposalArgs(raw json.RawMessage) (string, AgentConfigProposal, error) {
	return "", AgentConfigProposal{}, errors.New("not implemented")
}
