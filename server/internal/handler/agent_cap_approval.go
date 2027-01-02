package handler

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"slices"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/multica-ai/multica/server/internal/capability"
	"github.com/multica-ai/multica/server/internal/service"
	db "github.com/multica-ai/multica/server/pkg/db/generated"
	"github.com/multica-ai/multica/server/pkg/protocol"
	publicapiv1 "github.com/multica-ai/multica/server/pkg/publicapi/v1"
)

const agentTaskCapOperation = "agent.task-cap.update.v1"

type agentTaskCapChange struct {
	Before             int32  `json:"before"`
	MaxConcurrentTasks *int32 `json:"max_concurrent_tasks"`
}

func canProposeAgentSettings(ctx context.Context, q *db.Queries, target db.Agent, originator pgtype.UUID) bool {
	if !target.ID.Valid || target.Kind != "user" || target.ArchivedAt.Valid {
		return false
	}
	member, err := q.GetMemberByUserAndWorkspace(ctx, db.GetMemberByUserAndWorkspaceParams{UserID: originator, WorkspaceID: target.WorkspaceID})
	return err == nil && (member.UserID == target.OwnerID || capability.Can(member.Role, capability.AgentManageAny, capability.Resource{Visible: true, Listed: true}))
}

func agentTaskCapRevision(agent db.Agent) string {
	// Run reconciliation changes updated_at without changing cap configuration.
	fields, _ := json.Marshal([]any{
		uuidToString(agent.ID), uuidToString(agent.OwnerID), uuidToString(agent.RuntimeID), agent.MaxConcurrentTasks,
	})
	return sha256Hex(string(fields))
}

func checkAgentTaskCap(w http.ResponseWriter, r *http.Request, q *db.Queries, p db.AgentConfigProposal, agent db.Agent, task db.AgentTaskQueue, generation string) (agentTaskCapChange, bool) {
	var change agentTaskCapChange
	if agent.WorkspaceID != p.WorkspaceID || !canProposeAgentSettings(r.Context(), q, agent, task.OriginatorUserID) {
		writeError(w, http.StatusNotFound, "configuration proposal not found")
		return change, false
	}
	if !configApprovalCurrent(p, agentTaskCapRevision(agent), generation) ||
		json.Unmarshal(p.Changes, &change) != nil || change.MaxConcurrentTasks == nil ||
		validateAgentMaxConcurrentTasks(*change.MaxConcurrentTasks) != nil || change.Before != agent.MaxConcurrentTasks {
		writeError(w, http.StatusConflict, "agent settings proposal is no longer current")
		return change, false
	}
	return change, true
}

func (h *Handler) applyApprovedAgentSettings(w http.ResponseWriter, r *http.Request, tx pgx.Tx, q *db.Queries, p db.AgentConfigProposal, member db.Member, target db.Agent, settings approvedAgentSettings, source db.AgentTaskQueue) {
	ctx := r.Context()
	updated := target
	if settings.runtimeOrder != nil {
		if err := service.ApplyApprovedRuntimeOrder(ctx, q, target, *settings.runtimeOrder, p.ID, member.UserID); err != nil {
			writeError(w, http.StatusConflict, "failed to verify the runtime order update")
			return
		}
	} else {
		var ok bool
		updated, ok = h.writeApprovedAgentSettings(w, r, q, p, target, settings)
		if !ok {
			return
		}
	}
	if settings.args != nil {
		before, err := h.agentCustomArgs(target)
		if err != nil || service.RecordAgentArgsChange(ctx, q, target, target.RuntimeID, member.UserID, before, *settings.args) != nil {
			writeError(w, http.StatusInternalServerError, "failed to record approved argument change")
			return
		}
	}
	h.finishAgentSettingsApproval(w, r, tx, q, p, member, target, updated, source)
}

func (h *Handler) writeApprovedAgentSettings(w http.ResponseWriter, r *http.Request, q *db.Queries, p db.AgentConfigProposal, target db.Agent, settings approvedAgentSettings) (db.Agent, bool) {
	ctx := r.Context()
	params := settings.UpdateAgentParams
	if p.Operation.String == agentModelArgsResendOperation && !h.AgentSecrets.WritesSealed() {
		writeError(w, http.StatusServiceUnavailable, "sealed argument storage is unavailable")
		return target, false
	}
	if settings.args != nil {
		raw, _ := json.Marshal(*settings.args)
		if err := h.setAgentUpdateCustomArgs(&params, target.WorkspaceID, raw, p.Operation.String == agentModelArgsResendOperation); err != nil {
			writeError(w, http.StatusInternalServerError, "failed to prepare the agent argument update")
			return target, false
		}
	}
	updated, err := q.UpdateAgent(ctx, params)
	if err != nil || (params.MaxConcurrentTasks.Valid && updated.MaxConcurrentTasks != params.MaxConcurrentTasks.Int32) ||
		(params.Model.Valid && updated.Model != params.Model) {
		writeError(w, http.StatusInternalServerError, "failed to verify the agent settings update")
		return target, false
	}
	if p.Operation.String == agentProfileOperation {
		var saved agentProfileChange
		actual, readErr := readAgentProfile(updated)
		if json.Unmarshal(p.Changes, &saved) != nil || readErr != nil ||
			actual.Description != saved.After.Description || !slices.Equal(actual.ConversationStarters, saved.After.ConversationStarters) {
			writeError(w, http.StatusInternalServerError, "failed to verify the agent profile update")
			return target, false
		}
	}
	if settings.args != nil {
		if args, err := h.agentCustomArgs(updated); err != nil || !slices.Equal(args, *settings.args) {
			writeError(w, http.StatusInternalServerError, "failed to verify the agent argument update")
			return target, false
		}
	}
	if params.Model.Valid || settings.args != nil {
		if err := q.SyncApprovedAgentFallbackSettings(ctx, db.SyncApprovedAgentFallbackSettingsParams{
			AgentID: target.ID, SetModel: params.Model.Valid, SetArgs: settings.args != nil,
		}); err != nil {
			writeError(w, http.StatusInternalServerError, "failed to update the active runtime entry")
			return target, false
		}
	}
	return updated, true
}

func (h *Handler) finishAgentSettingsApproval(w http.ResponseWriter, r *http.Request, tx pgx.Tx, q *db.Queries, p db.AgentConfigProposal, member db.Member, target, updated db.Agent, source db.AgentTaskQueue) {
	ctx := r.Context()
	receipt, err := q.RecordConfigApproval(ctx, db.RecordConfigApprovalParams{ID: p.ID, AppliedBy: member.UserID, Operation: p.Operation})
	if errors.Is(err, pgx.ErrNoRows) {
		writeError(w, http.StatusConflict, "agent settings proposal is no longer current")
		return
	}
	var continuation *configContinuation
	if err == nil && (p.Operation.String == agentModelArgsResendOperation || p.Operation.String == agentRuntimeOrderOperation) {
		next, queueErr := queueConfigContinuation(ctx, q, receipt, source, "Agent settings approved",
			"The approved agent settings were applied. Verify the current configuration before continuing the original task.")
		continuation, err = &next, queueErr
	}
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) && pgErr.ConstraintName == "issue_wakeup_active_limit" {
		writeErrorCode(w, http.StatusConflict, "wakeup_capacity_exceeded", pgErr.Message+". Disable an existing wakeup and retry.")
		return
	}
	if err != nil || tx.Commit(ctx) != nil {
		writeError(w, http.StatusInternalServerError, "failed to apply agent settings")
		return
	}
	if h.TaskService != nil && updated.RuntimeID.Valid && target.MaxConcurrentTasks != updated.MaxConcurrentTasks {
		h.TaskService.NotifyRuntimeCapacityChanged(updated.RuntimeID)
	}
	h.publish(protocol.EventAgentStatus, uuidToString(p.WorkspaceID), string(publicapiv1.ActorMember), uuidToString(member.UserID),
		map[string]any{"agent_id": uuidToString(updated.ID)})
	writeAgentSettingsReceipt(w, receipt, continuation)
}

func writeAgentSettingsReceipt(w http.ResponseWriter, p db.AgentConfigProposal, continuation *configContinuation) {
	w.Header().Set("Cache-Control", "no-store")
	receipt := map[string]any{
		"id": uuidToString(p.ID), "status": p.Status, "operation": p.Operation.String,
		"changes":    json.RawMessage(p.Changes),
		"applied_by": uuidToString(p.AppliedBy), "applied_at": p.AppliedAt.Time,
	}
	if p.TargetAgentID.Valid {
		receipt["target_agent_id"] = uuidToString(p.TargetAgentID)
	}
	if continuation != nil {
		receipt["continuation"] = continuation
	}
	writeJSON(w, http.StatusOK, receipt)
}
