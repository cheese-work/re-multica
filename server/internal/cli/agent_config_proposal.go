package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"

	"github.com/google/uuid"
)

const AgentProfileProposalOperation = "agent.profile.update.v1"

// AgentConfigProposal is the body of POST /api/agents/{id}/config-proposals,
// shared by `multica agent propose-update` and the task-local MCP tool
// propose_agent_update so both submit the same proposal. A nil field keeps the
// current value; "" clears a text field and an empty list clears custom_args.
type AgentConfigProposal struct {
	RuntimeID            *string         `json:"runtime_id,omitempty"`
	Model                *string         `json:"model,omitempty"`
	ThinkingLevel        *string         `json:"thinking_level,omitempty"`
	ServiceTier          *string         `json:"service_tier,omitempty"`
	CustomArgs           *[]string       `json:"custom_args,omitempty"`
	Operation            string          `json:"operation,omitempty"`
	Description          *string         `json:"description,omitempty"`
	ConversationStarters json.RawMessage `json:"conversation_starters,omitempty"`
	Reason               string          `json:"reason"`
	RequestKey           string          `json:"request_key,omitempty"`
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

// proposalArgKeys are the exact argument names propose_agent_update takes.
var proposalArgKeys = map[string]bool{"agent_id": true, "runtime_id": true, "model": true, "thinking_level": true,
	"service_tier": true, "custom_args": true, "reason": true, "request_key": true}

// ParseAgentConfigProposalArgs reads propose_agent_update tool arguments:
// agent_id plus the proposal fields, each spelled exactly and set at most once.
// A null is refused, since it would otherwise read as "keep the current value".
// Errors are fixed text and never echo an argument name or value.
func ParseAgentConfigProposalArgs(raw json.RawMessage) (string, AgentConfigProposal, error) {
	var p AgentConfigProposal
	dec := json.NewDecoder(bytes.NewReader(raw))
	if tok, err := dec.Token(); err != nil || tok != json.Delim('{') {
		return "", p, errors.New("arguments must be one JSON object")
	}
	fields := map[string]json.RawMessage{}
	for dec.More() {
		tok, err := dec.Token()
		key, _ := tok.(string)
		var value json.RawMessage
		switch {
		case err != nil || dec.Decode(&value) != nil:
			return "", p, errors.New("arguments must be one JSON object")
		case !proposalArgKeys[key]:
			return "", p, errors.New("unknown argument; use agent_id, runtime_id, model, thinking_level, service_tier, custom_args, reason or request_key, spelled exactly")
		case fields[key] != nil:
			return "", p, fmt.Errorf("%s is set more than once", key)
		case bytes.Equal(bytes.TrimSpace(value), []byte("null")):
			return "", p, fmt.Errorf("%s must not be null; omit it to keep the current value", key)
		}
		fields[key] = value
	}
	if _, err := dec.Token(); err != nil {
		return "", p, errors.New("arguments must be one JSON object")
	}
	if _, err := dec.Token(); err != io.EOF {
		return "", p, errors.New("arguments must be one JSON object")
	}
	var agentID string
	if err := json.Unmarshal(fields["agent_id"], &agentID); err != nil || strings.TrimSpace(agentID) == "" {
		return "", p, errors.New("agent_id is required")
	}
	normalized, _ := json.Marshal(fields)
	if err := json.Unmarshal(normalized, &p); err != nil {
		return "", p, errors.New("arguments have the wrong type; text fields take strings and custom_args a list of strings")
	}
	return agentID, p, nil
}
