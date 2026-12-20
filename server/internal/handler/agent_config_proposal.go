package handler

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"unicode/utf8"

	"github.com/go-chi/chi/v5"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/multica-ai/multica/server/internal/agentsecret"
	"github.com/multica-ai/multica/server/internal/service"
	"github.com/multica-ai/multica/server/internal/util"
	"github.com/multica-ai/multica/server/pkg/agent"
	db "github.com/multica-ai/multica/server/pkg/db/generated"
)

const maxAgentConfigProposalReason = 500

// proposedAgentConfig holds the fields an agent run may propose. A nil field
// keeps the current value. For model, thinking_level and service_tier "" clears
// the value; for custom_args [] clears the list.
type proposedAgentConfig struct {
	RuntimeID     *string   `json:"runtime_id,omitempty"`
	Model         *string   `json:"model,omitempty"`
	ThinkingLevel *string   `json:"thinking_level,omitempty"`
	ServiceTier   *string   `json:"service_tier,omitempty"`
	CustomArgs    *[]string `json:"custom_args,omitempty"`
}

type agentConfigProposalRequest struct {
	proposedAgentConfig
	Reason     string `json:"reason"`
	RequestKey string `json:"request_key"`
}

type AgentConfigProposalChange struct {
	Field  string `json:"field"`
	Action string `json:"action"` // set, clear or retain
	Before any    `json:"before"`
	After  any    `json:"after"`
}

type AgentConfigProposalResponse struct {
	ID               string                      `json:"id"`
	Status           string                      `json:"status"`
	TargetAgentID    string                      `json:"target_agent_id"`
	RequesterAgentID string                      `json:"requester_agent_id"`
	TaskID           string                      `json:"task_id"`
	SourceKind       string                      `json:"source_kind"`
	SourceID         string                      `json:"source_id"`
	Reason           string                      `json:"reason"`
	Changes          []AgentConfigProposalChange `json:"changes"`
	CreatedAt        string                      `json:"created_at"`
}

// CreateAgentConfigProposal records an agent run's request to change an
// agent's runtime settings, bound to the comment or chat message that started
// the run. It never changes the agent or starts a run; applying a proposal is
// a separate human decision.
func (h *Handler) CreateAgentConfigProposal(w http.ResponseWriter, r *http.Request) {
	if r.Header.Get("X-Actor-Source") != "task_token" {
		writeError(w, http.StatusForbidden, "only an agent run can propose agent changes")
		return
	}
	target, ok := h.loadAgentForUser(w, r, chi.URLParam(r, "id"))
	if !ok {
		return
	}
	req, err := decodeAgentConfigProposal(r.Body)
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	task, sourceKind, sourceID, status, msg := h.agentConfigProposalSource(r, target.WorkspaceID)
	if status == 0 {
		status, msg = h.validateAgentConfigProposal(r, target, req.proposedAgentConfig)
	}
	if status != 0 {
		writeError(w, status, msg)
		return
	}
	storedArgs, err := h.agentCustomArgs(target)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "failed to read agent settings")
		return
	}
	before, _ := json.Marshal([]any{uuidToString(target.ID), uuidToString(target.OwnerID), timestampToString(target.UpdatedAt),
		uuidToString(target.RuntimeID), target.Model.String, target.ThinkingLevel.String, target.ServiceTier.String, storedArgs})
	changes, _ := json.Marshal(req.proposedAgentConfig)
	input, _ := json.Marshal([]any{uuidToString(target.ID), json.RawMessage(changes), req.Reason})
	digest := sha256Hex(string(input))
	key := req.RequestKey
	if key == "" {
		key = "auto:" + digest
	}
	row, err := h.Queries.CreateAgentConfigProposal(r.Context(), db.CreateAgentConfigProposalParams{
		WorkspaceID: target.WorkspaceID, TargetAgentID: target.ID, RequesterAgentID: task.AgentID, TaskID: task.ID,
		SourceKind: sourceKind, SourceID: sourceID, RequestKey: key, InputDigest: digest,
		Changes: changes, Reason: req.Reason, BeforeHash: sha256Hex(string(before)),
	})
	code := http.StatusCreated
	if errors.Is(err, pgx.ErrNoRows) {
		code = http.StatusOK
		row, err = h.Queries.GetAgentConfigProposalByRequestKey(r.Context(), db.GetAgentConfigProposalByRequestKeyParams{
			WorkspaceID: target.WorkspaceID, TaskID: task.ID, RequestKey: key,
		})
		if err == nil && row.InputDigest != digest {
			writeError(w, http.StatusConflict, "request_key was already used for a different proposal in this run")
			return
		}
	}
	if err != nil {
		writeError(w, http.StatusInternalServerError, "failed to save proposal")
		return
	}
	writeJSON(w, code, AgentConfigProposalResponse{
		ID: uuidToString(row.ID), Status: row.Status, TargetAgentID: uuidToString(row.TargetAgentID),
		RequesterAgentID: uuidToString(row.RequesterAgentID), TaskID: uuidToString(row.TaskID),
		SourceKind: row.SourceKind, SourceID: uuidToString(row.SourceID), Reason: row.Reason,
		Changes: agentConfigProposalDiff(target, storedArgs, req.proposedAgentConfig), CreatedAt: timestampToString(row.CreatedAt),
	})
}

// decodeAgentConfigProposal accepts one JSON object with exact, unique field
// names and no null values, so every proposal means exactly one thing.
func decodeAgentConfigProposal(body io.Reader) (agentConfigProposalRequest, error) {
	var req agentConfigProposalRequest
	allowed := map[string]bool{"runtime_id": true, "model": true, "thinking_level": true, "service_tier": true, "custom_args": true, "reason": true, "request_key": true}
	dec := json.NewDecoder(io.LimitReader(body, 64<<10))
	if tok, err := dec.Token(); err != nil || tok != json.Delim('{') {
		return req, errors.New("request body must be a JSON object")
	}
	fields := map[string]json.RawMessage{}
	for dec.More() {
		tok, err := dec.Token()
		if err != nil {
			return req, errors.New("invalid request body")
		}
		key, _ := tok.(string)
		var value json.RawMessage
		if err := dec.Decode(&value); err != nil {
			return req, errors.New("invalid request body")
		}
		switch {
		case !allowed[key]:
			return req, fmt.Errorf("unknown field %q", key)
		case fields[key] != nil:
			return req, fmt.Errorf("duplicate field %q", key)
		case bytes.Equal(value, []byte("null")):
			return req, fmt.Errorf("%s must not be null; omit it to keep the current value", key)
		}
		fields[key] = value
	}
	if _, err := dec.Token(); err != nil {
		return req, errors.New("invalid request body")
	}
	normalized, _ := json.Marshal(fields)
	if err := json.Unmarshal(normalized, &req); err != nil {
		return req, errors.New("invalid request body")
	}
	c := req.proposedAgentConfig
	req.Reason = strings.TrimSpace(req.Reason)
	switch {
	case c.RuntimeID == nil && c.Model == nil && c.ThinkingLevel == nil && c.ServiceTier == nil && c.CustomArgs == nil:
		return req, errors.New("propose at least one of runtime_id, model, thinking_level, service_tier or custom_args")
	case req.Reason == "" || utf8.RuneCountInString(req.Reason) > maxAgentConfigProposalReason:
		return req, fmt.Errorf("reason is required and must be %d characters or fewer", maxAgentConfigProposalReason)
	case len(req.RequestKey) > 128:
		return req, errors.New("request_key must be 128 characters or fewer")
	}
	if _, masked := agentsecret.MaskArgs(strings.Fields(req.Reason)); masked {
		return req, errors.New("reason must not contain credentials")
	}
	if c.CustomArgs != nil {
		if _, masked := agentsecret.MaskArgs(*c.CustomArgs); masked || agentsecret.HasMaskedValue(*c.CustomArgs) {
			return req, errors.New("custom_args must not carry credentials; reference them through the agent's environment instead")
		}
	}
	return req, nil
}

// agentConfigProposalSource binds the proposal to the active run and to the
// comment or chat message that started it, all read from server records.
func (h *Handler) agentConfigProposalSource(r *http.Request, workspaceID pgtype.UUID) (db.AgentTaskQueue, string, pgtype.UUID, int, string) {
	ctx := r.Context()
	none := pgtype.UUID{}
	taskID, err := util.ParseUUID(r.Header.Get("X-Task-ID"))
	if err != nil {
		return db.AgentTaskQueue{}, "", none, http.StatusForbidden, "only an agent run can propose agent changes"
	}
	task, err := h.Queries.GetAgentTask(ctx, taskID)
	if err != nil || uuidToString(task.AgentID) != r.Header.Get("X-Agent-ID") {
		return task, "", none, http.StatusForbidden, "only an agent run can propose agent changes"
	}
	if task.Status != "running" && task.Status != "dispatched" {
		return task, "", none, http.StatusForbidden, "this run is no longer active"
	}
	if task.ChatSessionID.Valid {
		if _, err := h.Queries.GetChatSessionInWorkspace(ctx, db.GetChatSessionInWorkspaceParams{ID: task.ChatSessionID, WorkspaceID: workspaceID}); err != nil {
			return task, "", none, http.StatusNotFound, "agent not found"
		}
		inputTaskID := task.ChatInputTaskID
		if !inputTaskID.Valid {
			inputTaskID = task.ID
		}
		messages, err := h.Queries.ListChatInputMessages(ctx, inputTaskID)
		if err == nil && len(messages) > 0 {
			return task, "chat_message", messages[len(messages)-1].ID, 0, ""
		}
	} else if task.TriggerCommentID.Valid {
		comment, err := h.Queries.GetCommentInWorkspace(ctx, db.GetCommentInWorkspaceParams{ID: task.TriggerCommentID, WorkspaceID: workspaceID})
		if err != nil {
			return task, "", none, http.StatusNotFound, "agent not found"
		}
		if !comment.DeletedAt.Valid && comment.IssueID == task.IssueID {
			return task, "comment", comment.ID, 0, ""
		}
	}
	return task, "", none, http.StatusConflict, "this run has no source comment or chat message to attach a proposal to"
}

// validateAgentConfigProposal checks the configuration the agent would have if
// the proposal were applied, so a stale or incompatible carried-over value is
// refused now rather than at approval.
func (h *Handler) validateAgentConfigProposal(r *http.Request, existing db.Agent, c proposedAgentConfig) (int, string) {
	runtimeID, moved := existing.RuntimeID, c.RuntimeID != nil
	var provider string
	if moved {
		id, err := util.ParseUUID(*c.RuntimeID)
		if err != nil {
			return http.StatusBadRequest, "invalid runtime_id"
		}
		runtime, err := h.Queries.GetAgentRuntimeForWorkspace(r.Context(), db.GetAgentRuntimeForWorkspaceParams{ID: id, WorkspaceID: existing.WorkspaceID})
		if err != nil {
			return http.StatusBadRequest, "invalid runtime_id"
		}
		if runtime.Visibility == "private" && !service.RuntimeAllowsUser(runtime, existing.OwnerID) {
			return http.StatusForbidden, "the agent owner does not have access to this runtime"
		}
		runtimeID, provider = runtime.ID, runtime.Provider
	} else if p, ok := h.resolveAgentProvider(r, existing.WorkspaceID, runtimeID); ok {
		provider = p
	} else {
		return http.StatusBadRequest, "cannot resolve agent runtime"
	}
	if provider == "qoder_cloud" {
		return http.StatusBadRequest, "proposals are not supported for this runtime"
	}
	if c.CustomArgs != nil || moved {
		args := []string{}
		if c.CustomArgs != nil {
			args = *c.CustomArgs
		} else if stored, err := h.agentCustomArgs(existing); err == nil {
			args = stored
		} else {
			return http.StatusInternalServerError, "failed to read existing custom_args"
		}
		if err := agent.ValidateCustomArgs(provider, args); err != nil {
			return http.StatusBadRequest, err.Error()
		}
	}
	model := proposedText(existing.Model, c.Model)
	if (moved || c.Model != nil) && agent.ModelKnownIncompatibleWithProvider(provider, model) {
		return http.StatusBadRequest, fmt.Sprintf("model %q does not fit runtime %q; propose a model for it or model \"\" to clear it", model, provider)
	}
	if thinking := proposedText(existing.ThinkingLevel, c.ThinkingLevel); thinking != "" && (moved || c.Model != nil || c.ThinkingLevel != nil) {
		if !agent.IsKnownThinkingValue(provider, thinking) {
			return http.StatusBadRequest, thinkingLevelRejection(provider, thinking)
		}
		switch h.acpThinkingDecision(r.Context(), provider, runtimeID, model, thinking) {
		case acpEffortAbsent:
			return http.StatusBadRequest, thinkingCapabilityRejection(provider)
		case acpEffortUnknown:
			return http.StatusBadRequest, thinkingCapabilityUnknownRejection(provider)
		}
		if strings.TrimSpace(model) == "" && agent.ThinkingLevelRejectedWithoutModel(provider) {
			return http.StatusBadRequest, thinkingNeedsExplicitModelRejection(provider)
		}
	}
	if tier := proposedText(existing.ServiceTier, c.ServiceTier); tier != "" && (moved || c.ServiceTier != nil) && !agent.IsKnownServiceTier(provider, tier) {
		return http.StatusBadRequest, fmt.Sprintf("service_tier %q is not valid for runtime %q; propose service_tier \"\" to clear it", tier, provider)
	}
	return 0, ""
}

func proposedText(current pgtype.Text, proposed *string) string {
	if proposed != nil {
		return *proposed
	}
	return current.String
}

// agentConfigProposalDiff lists every proposed field with its current value.
// Arguments are masked on both sides, and a runtime move shows the arguments
// it keeps.
func agentConfigProposalDiff(existing db.Agent, storedArgs []string, c proposedAgentConfig) []AgentConfigProposalChange {
	out := []AgentConfigProposalChange{}
	text := func(field, before string, after *string) {
		if after == nil {
			return
		}
		action := "set"
		if *after == "" {
			action = "clear"
		}
		out = append(out, AgentConfigProposalChange{Field: field, Action: action, Before: before, After: *after})
	}
	text("runtime_id", uuidToString(existing.RuntimeID), c.RuntimeID)
	text("model", existing.Model.String, c.Model)
	text("thinking_level", existing.ThinkingLevel.String, c.ThinkingLevel)
	text("service_tier", existing.ServiceTier.String, c.ServiceTier)
	before, _ := agentsecret.MaskArgs(storedArgs)
	if c.CustomArgs != nil {
		action := "set"
		if len(*c.CustomArgs) == 0 {
			action = "clear"
		}
		out = append(out, AgentConfigProposalChange{Field: "custom_args", Action: action, Before: before, After: *c.CustomArgs})
	} else if c.RuntimeID != nil {
		out = append(out, AgentConfigProposalChange{Field: "custom_args", Action: "retain", Before: before, After: before})
	}
	return out
}
