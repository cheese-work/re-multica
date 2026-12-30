package handler

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/multica-ai/multica/server/internal/capability"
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

func (h *Handler) applyApprovedAgentSettings(w http.ResponseWriter, r *http.Request, tx pgx.Tx, q *db.Queries, p db.AgentConfigProposal, member db.Member, target db.Agent, settings approvedAgentSettings) {
	ctx := r.Context()
	params := settings.UpdateAgentParams
	if settings.clearArgs {
		if err := h.setAgentUpdateCustomArgs(&params, target.WorkspaceID, []byte("[]")); err != nil {
			writeError(w, http.StatusInternalServerError, "failed to prepare the agent argument update")
			return
		}
	}
	updated, err := q.UpdateAgent(ctx, params)
	if err != nil || (params.MaxConcurrentTasks.Valid && updated.MaxConcurrentTasks != params.MaxConcurrentTasks.Int32) ||
		(params.Model.Valid && updated.Model != params.Model) {
		writeError(w, http.StatusInternalServerError, "failed to verify the agent settings update")
		return
	}
	if settings.clearArgs {
		if args, err := h.agentCustomArgs(updated); err != nil || len(args) != 0 {
			writeError(w, http.StatusInternalServerError, "failed to verify the agent argument update")
			return
		}
	}
	receipt, err := q.RecordConfigApproval(ctx, db.RecordConfigApprovalParams{ID: p.ID, AppliedBy: member.UserID, Operation: p.Operation})
	if errors.Is(err, pgx.ErrNoRows) {
		writeError(w, http.StatusConflict, "agent settings proposal is no longer current")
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
	writeAgentSettingsReceipt(w, receipt)
}

func writeAgentSettingsReceipt(w http.ResponseWriter, p db.AgentConfigProposal) {
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, map[string]any{
		"id": uuidToString(p.ID), "status": p.Status, "operation": p.Operation.String,
		"target_agent_id": uuidToString(p.TargetAgentID), "changes": json.RawMessage(p.Changes),
		"applied_by": uuidToString(p.AppliedBy), "applied_at": p.AppliedAt.Time,
	})
}
