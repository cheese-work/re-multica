package handler

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"slices"

	"github.com/jackc/pgx/v5/pgtype"
	"github.com/multica-ai/multica/server/internal/auth"
	"github.com/multica-ai/multica/server/pkg/agent"
	db "github.com/multica-ai/multica/server/pkg/db/generated"
)

const agentModelArgsOperation = "agent.model-args.update.v1"

type agentModelArgsChange struct {
	Model          *string   `json:"model,omitempty"`
	CustomArgs     *[]string `json:"custom_args,omitempty"`
	BeforeModel    *string   `json:"before_model,omitempty"`
	SecretArgument string    `json:"secret_argument,omitempty"`
	BeforeArgCount *int      `json:"before_custom_arg_count,omitempty"`
}

func isAgentSettingsApproval(operation string) bool {
	return operation == agentProfileOperation || operation == agentTaskCapOperation || operation == agentRuntimeOrderOperation || isAgentModelApproval(operation)
}

func isAgentModelApproval(operation string) bool {
	return operation == agentModelArgsOperation || operation == agentModelArgsResendOperation
}

func agentModelArgsOnly(c proposedAgentConfig) bool {
	return c.RuntimeID == nil && c.ThinkingLevel == nil && c.ServiceTier == nil &&
		(c.Model != nil || c.CustomArgs != nil) && (c.CustomArgs == nil || len(*c.CustomArgs) == 0)
}

// Bind the reviewed state without persisting a plaintext argument or an unkeyed digest of it.
func agentModelArgsRevision(target db.Agent, state agentConfigProposalState) string {
	values, _ := json.Marshal([]any{
		agentModelArgsOperation, target.ID, target.OwnerID, target.RuntimeID, state.Runtime.Provider,
		target.Model, target.ThinkingLevel, target.ServiceTier, state.Args, state.Models,
	})
	mac := hmac.New(sha256.New, auth.JWTSecret())
	mac.Write(values)
	return hex.EncodeToString(mac.Sum(nil))
}

func modelArgsPreview(target db.Agent, c proposedAgentConfig, state agentConfigProposalState) agentModelArgsChange {
	change := agentModelArgsChange{Model: c.Model, CustomArgs: c.CustomArgs}
	if c.Model != nil {
		oldModel := target.Model.String
		if oldModel == "" || (!configProposalHasCredential(oldModel) && slices.ContainsFunc(state.Models, func(m ModelEntry) bool { return m.ID == oldModel })) {
			change.BeforeModel = &oldModel
		}
	}
	if c.CustomArgs != nil {
		count := len(state.Args)
		change.BeforeArgCount = &count
	}
	return change
}

// Sample the catalog before taking database locks; the cache can be remote.
type agentApprovalCatalog struct {
	runtimeID pgtype.UUID
	provider  string
	models    []ModelEntry
}

func (h *Handler) readAgentApprovalCatalog(ctx context.Context, p db.AgentConfigProposal) *agentApprovalCatalog {
	a, err := h.Queries.GetAgentInWorkspace(ctx, db.GetAgentInWorkspaceParams{ID: p.TargetAgentID, WorkspaceID: p.WorkspaceID})
	if err != nil {
		return &agentApprovalCatalog{}
	}
	runtime, err := h.Queries.GetAgentRuntimeForWorkspace(ctx, db.GetAgentRuntimeForWorkspaceParams{ID: a.RuntimeID, WorkspaceID: p.WorkspaceID})
	if err != nil {
		return &agentApprovalCatalog{}
	}
	catalog := &agentApprovalCatalog{runtimeID: runtime.ID, provider: runtime.Provider}
	if cached, _ := h.currentModelCatalog(ctx, uuidToString(runtime.ID), runtime.Provider); cached != nil {
		catalog.models = cached.Models
	}
	return catalog
}

type approvedAgentSettings struct {
	db.UpdateAgentParams
	args         *[]string
	runtimeOrder *[]pgtype.UUID
}

// validateAgentSettingsApproval returns writer parameters only for the saved typed operation.
func (h *Handler) validateAgentSettingsApproval(w http.ResponseWriter, r *http.Request, q *db.Queries, p db.AgentConfigProposal, target db.Agent, task db.AgentTaskQueue, generation string, catalog *agentApprovalCatalog, resendArgs *[]string) (approvedAgentSettings, bool) {
	params := approvedAgentSettings{UpdateAgentParams: db.UpdateAgentParams{ID: p.TargetAgentID}}
	if p.Operation.String == agentTaskCapOperation {
		change, ok := checkAgentTaskCap(w, r, q, p, target, task, generation)
		if ok {
			params.MaxConcurrentTasks = pgtype.Int4{Int32: *change.MaxConcurrentTasks, Valid: true}
		}
		return params, ok
	}
	if target.WorkspaceID != p.WorkspaceID || !canProposeAgentSettings(r.Context(), q, target, task.OriginatorUserID) {
		writeError(w, http.StatusNotFound, "configuration proposal not found")
		return params, false
	}
	if p.Operation.String == agentProfileOperation {
		ok := checkAgentProfileApproval(w, p, target, generation, &params.UpdateAgentParams)
		return params, ok
	}
	var change agentModelArgsChange
	err := json.Unmarshal(p.Changes, &change)
	c := proposedAgentConfig{Model: change.Model, CustomArgs: change.CustomArgs}
	valid := agentModelArgsOnly(c)
	expected := "pending"
	if p.Operation.String == agentModelArgsResendOperation {
		valid = change.SecretArgument == "--api-key" && change.CustomArgs == nil &&
			(task.Status == "running" || task.Status == "dispatched")
		c.CustomArgs = &[]string{}
		if resendArgs != nil {
			expected = configApprovalAwaitingCaller
			c.CustomArgs = resendArgs
		}
	}
	if err != nil || !valid {
		writeError(w, http.StatusConflict, "invalid saved agent settings proposal")
		return params, false
	}
	state, status, _ := h.validateAgentConfigProposal(r, q, target, c, catalog)
	if status != 0 || p.Status != expected || !configApprovalMatches(p, agentModelArgsRevision(target, state), generation) ||
		(resendArgs != nil && agent.ValidateCustomArgs(state.Runtime.Provider, *resendArgs) != nil) {
		writeError(w, http.StatusConflict, "agent settings proposal is no longer current")
		return params, false
	}
	if c.Model != nil {
		params.Model = pgtype.Text{String: *c.Model, Valid: true}
	}
	params.args = c.CustomArgs
	return params, true
}
