package handler

import (
	"encoding/json"
	"net/http"
	"os"
	"slices"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/multica-ai/multica/server/internal/auth"
	"github.com/multica-ai/multica/server/internal/capability"
	"github.com/multica-ai/multica/server/internal/middleware"
	"github.com/multica-ai/multica/server/internal/projectaccess"
	db "github.com/multica-ai/multica/server/pkg/db/generated"
)

const passkeyCeremonyConfigApproval = "config_approval"

func (h *Handler) BeginRepoAddApproval(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	member, sessionID, generation, ok := h.authorizeRepoApproval(w, r)
	if !ok {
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
	if _, ok := reviewRepoAddSource(w, r, h.Queries, h.DB, proposal, member, false, "repository proposal not found"); !ok {
		return
	}
	workspace, err := h.Queries.GetWorkspace(ctx, member.WorkspaceID)
	if err != nil {
		writeError(w, http.StatusNotFound, "workspace not found")
		return
	}
	if !repoApprovalCurrent(proposal, workspace, generation) {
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

func (h *Handler) authorizeRepoApproval(w http.ResponseWriter, r *http.Request) (db.Member, string, string, bool) {
	generation := strings.TrimSpace(os.Getenv("MULTICA_CONFIG_APPROVAL_GENERATION"))
	if generation == "" {
		http.NotFound(w, r)
		return db.Member{}, "", "", false
	}
	member, sessionID, ok := h.repoApprovalOwner(w, r)
	return member, sessionID, generation, ok
}

func (h *Handler) repoApprovalOwner(w http.ResponseWriter, r *http.Request) (db.Member, string, bool) {
	token, _ := sessionTokenFromRequest(r)
	sessionID := auth.SessionIDFromToken(token)
	if !middleware.IsPrimaryLoginSession(r.Context()) || sessionID == "" {
		writeError(w, http.StatusForbidden, "sign in to approve a configuration change")
		return db.Member{}, "", false
	}
	member, ok := h.requireWorkspaceMember(w, r, workspaceIDFromURL(r, "id"), "workspace not found")
	if !ok {
		return db.Member{}, "", false
	}
	if !capability.Can(member.Role, capability.WorkspaceConfigApprove, capability.Resource{Visible: true, Listed: true}) {
		writeError(w, http.StatusForbidden, "only a workspace owner can approve this change")
		return db.Member{}, "", false
	}
	return member, sessionID, true
}

func repoApprovalCurrent(p db.AgentConfigProposal, ws db.Workspace, generation string) bool {
	return p.Status == "pending" && p.ApprovalGeneration.String == generation &&
		p.ExpiresAt.Valid && p.ExpiresAt.Time.After(time.Now()) && p.BeforeHash == sha256Hex(string(ws.Repos))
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

func reviewRepoAddSource(w http.ResponseWriter, r *http.Request, q *db.Queries, conn dbExecutor, p db.AgentConfigProposal, member db.Member, lockAccess bool, notFound string) (db.AgentTaskQueue, bool) {
	ctx := r.Context()
	task, err := q.GetAgentTaskInWorkspace(ctx, db.GetAgentTaskInWorkspaceParams{ID: p.TaskID, WorkspaceID: p.WorkspaceID})
	if err != nil || task.AgentID != p.RequesterAgentID || task.DocID.Valid || (task.Status == "cancelled" && p.Status != "applied") {
		writeError(w, http.StatusNotFound, notFound)
		return db.AgentTaskQueue{}, false
	}
	if lockAccess {
		if _, err := conn.Exec(ctx, `SELECT 1 FROM member WHERE workspace_id = $1 AND user_id = $2 FOR SHARE NOWAIT`,
			p.WorkspaceID, task.OriginatorUserID); err != nil {
			writeError(w, http.StatusConflict, "repository proposal source changed; try again")
			return db.AgentTaskQueue{}, false
		}
	}
	if !canProposeWorkspaceRepo(ctx, q, p.WorkspaceID, task.OriginatorUserID) {
		writeError(w, http.StatusNotFound, notFound)
		return db.AgentTaskQueue{}, false
	}
	projects, err := projectaccess.TaskProjects(ctx, q, task)
	if err != nil {
		writeProjectAccessError(w, r, uuidToString(p.WorkspaceID), err)
		return db.AgentTaskQueue{}, false
	}
	hidden, err := projectaccess.ForMember(ctx, q, member)
	if err != nil {
		writeProjectAccessError(w, r, uuidToString(p.WorkspaceID), err)
		return db.AgentTaskQueue{}, false
	}
	if !hidden.CanSeeProjects(projects) || slices.Contains(projects, projectaccess.Unresolved) {
		writeError(w, http.StatusNotFound, notFound)
		return db.AgentTaskQueue{}, false
	}
	if lockAccess && len(projects) > 0 {
		// Project deletion locks the project before its issues. Do not wait
		// on a project while holding a source issue lock.
		_, err = conn.Exec(ctx, `SELECT 1 FROM project WHERE workspace_id = $1 AND id = ANY($2::uuid[])
			ORDER BY id FOR SHARE NOWAIT`, p.WorkspaceID, projects)
		if err == nil {
			_, err = conn.Exec(ctx, `SELECT 1 FROM project_member
				WHERE workspace_id = $1 AND user_id = $2 AND project_id = ANY($3::uuid[]) FOR SHARE NOWAIT`,
				p.WorkspaceID, member.UserID, projects)
		}
		if err != nil {
			writeError(w, http.StatusConflict, "repository proposal source changed; try again")
			return db.AgentTaskQueue{}, false
		}
		hidden, err = projectaccess.ForMember(ctx, q, member)
		if err != nil {
			writeProjectAccessError(w, r, uuidToString(p.WorkspaceID), err)
			return db.AgentTaskQueue{}, false
		}
		if !hidden.CanSeeProjects(projects) {
			writeError(w, http.StatusNotFound, notFound)
			return db.AgentTaskQueue{}, false
		}
	}
	switch p.SourceKind {
	case "comment":
		comment, err := q.GetCommentInWorkspace(ctx, db.GetCommentInWorkspaceParams{ID: p.SourceID, WorkspaceID: p.WorkspaceID})
		if err == nil && !comment.DeletedAt.Valid && comment.IssueID == task.IssueID && task.TriggerCommentID == p.SourceID {
			return task, true
		}
	case "chat_message":
		var id pgtype.UUID
		if task.OriginatorUserID == member.UserID &&
			conn.QueryRow(ctx, chatProposalSource, p.TaskID, p.WorkspaceID, p.SourceID).Scan(&id) == nil && id == p.SourceID {
			return task, true
		}
	}
	writeError(w, http.StatusNotFound, notFound)
	return db.AgentTaskQueue{}, false
}
