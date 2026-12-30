package handler

import (
	"encoding/json"
	"net/http"
	"os"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/multica-ai/multica/server/internal/auth"
	"github.com/multica-ai/multica/server/internal/capability"
	"github.com/multica-ai/multica/server/internal/middleware"
	db "github.com/multica-ai/multica/server/pkg/db/generated"
)

const passkeyCeremonyConfigApproval = "config_approval"

func (h *Handler) BeginRepoAddApproval(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	generation := strings.TrimSpace(os.Getenv("MULTICA_CONFIG_APPROVAL_GENERATION"))
	if generation == "" {
		http.NotFound(w, r)
		return
	}
	token, _ := sessionTokenFromRequest(r)
	sessionID := auth.SessionIDFromToken(token)
	if !middleware.IsPrimaryLoginSession(ctx) || sessionID == "" {
		writeError(w, http.StatusForbidden, "sign in to approve a configuration change")
		return
	}
	member, ok := h.requireWorkspaceMember(w, r, workspaceIDFromURL(r, "id"), "workspace not found")
	if !ok {
		return
	}
	if !capability.Can(member.Role, capability.WorkspaceConfigApprove, capability.Resource{Visible: true, Listed: true}) {
		writeError(w, http.StatusForbidden, "only a workspace owner can approve this change")
		return
	}
	id, ok := parseUUIDOrBadRequest(w, chi.URLParam(r, "proposalId"), "proposal id")
	if !ok {
		return
	}
	proposal, err := h.Queries.GetRepoAddApproval(ctx, db.GetRepoAddApprovalParams{ID: id, WorkspaceID: member.WorkspaceID})
	if err != nil {
		writeError(w, http.StatusNotFound, "repository proposal not found")
		return
	}
	if !h.canReviewRepoAddSource(w, r, proposal, member.UserID) {
		return
	}
	workspace, err := h.Queries.GetWorkspace(ctx, member.WorkspaceID)
	if err != nil {
		writeError(w, http.StatusNotFound, "workspace not found")
		return
	}
	if proposal.Status != "pending" || proposal.ApprovalGeneration.String != generation ||
		!proposal.ExpiresAt.Valid || !proposal.ExpiresAt.Time.After(time.Now()) ||
		proposal.BeforeHash != sha256Hex(string(workspace.Repos)) {
		writeError(w, http.StatusConflict, "repository proposal is no longer current")
		return
	}
	if !h.requirePasskeysAvailable(w) {
		return
	}
	user, ok := h.loadLiveUser(w, r, uuidToString(member.UserID))
	if !ok {
		return
	}
	period, err := readTwoFactorPeriod(ctx, h.Queries, user.ID)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "failed to read the passkey setup")
		return
	}
	h.beginPasskeyAssertion(w, r, user, repoApprovalScope(proposal, sessionID, period))
}

func repoApprovalScope(p db.AgentConfigProposal, sessionID string, period twoFactorPeriod) passkeyCeremonyScope {
	binding, _ := json.Marshal([]string{
		uuidToString(p.WorkspaceID), uuidToString(p.ID), p.Operation.String,
		p.InputDigest, p.BeforeHash, p.ApprovalGeneration.String,
		sessionID, uuidToString(period.id),
	})
	return passkeyCeremonyScope{
		purpose: passkeyCeremonyConfigApproval, confirmationBinding: sha256Hex(string(binding)),
	}
}

func (h *Handler) canReviewRepoAddSource(w http.ResponseWriter, r *http.Request, p db.AgentConfigProposal, userID pgtype.UUID) bool {
	ctx := r.Context()
	task, err := h.Queries.GetAgentTaskInWorkspace(ctx, db.GetAgentTaskInWorkspaceParams{ID: p.TaskID, WorkspaceID: p.WorkspaceID})
	if err != nil || task.AgentID != p.RequesterAgentID || task.Status == "cancelled" ||
		!canProposeWorkspaceRepo(ctx, h.Queries, p.WorkspaceID, task.OriginatorUserID) {
		writeError(w, http.StatusNotFound, "repository proposal not found")
		return false
	}
	if !h.requireTaskVisible(w, r, uuidToString(p.WorkspaceID), task, http.StatusNotFound, "repository proposal not found") {
		return false
	}
	switch p.SourceKind {
	case "comment":
		comment, err := h.Queries.GetCommentInWorkspace(ctx, db.GetCommentInWorkspaceParams{ID: p.SourceID, WorkspaceID: p.WorkspaceID})
		if err == nil && !comment.DeletedAt.Valid && comment.IssueID == task.IssueID && task.TriggerCommentID == p.SourceID {
			return true
		}
	case "chat_message":
		var id pgtype.UUID
		if task.OriginatorUserID == userID &&
			h.DB.QueryRow(ctx, chatProposalSource, p.TaskID, p.WorkspaceID, p.SourceID).Scan(&id) == nil && id == p.SourceID {
			return true
		}
	}
	writeError(w, http.StatusNotFound, "repository proposal not found")
	return false
}
