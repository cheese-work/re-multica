package handler

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/jackc/pgx/v5"
	"github.com/multica-ai/multica/server/internal/capability"
	"github.com/multica-ai/multica/server/internal/inbox"
	"github.com/multica-ai/multica/server/internal/middleware"
	"github.com/multica-ai/multica/server/internal/projectaccess"
	db "github.com/multica-ai/multica/server/pkg/db/generated"
	publicapiv1 "github.com/multica-ai/multica/server/pkg/publicapi/v1"
)

func configApprovalSupportsWaiting(p db.AgentConfigProposal) bool {
	return p.Operation.String == agentProfileOperation || p.Operation.String == workspaceRepoAddOperation
}

func configApprovalApprover(ctx context.Context, q *db.Queries, task db.AgentTaskQueue, p db.AgentConfigProposal) (db.Member, error) {
	members, err := q.ListMembers(ctx, p.WorkspaceID)
	if err != nil {
		return db.Member{}, err
	}
	projects, err := projectaccess.TaskProjects(ctx, q, task)
	if err != nil {
		return db.Member{}, err
	}
	for _, member := range members {
		if !capability.Can(member.Role, capability.WorkspaceConfigApprove, capability.Resource{Visible: true, Listed: true}) {
			continue
		}
		hidden, err := projectaccess.ForMember(ctx, q, member)
		if err != nil {
			return db.Member{}, err
		}
		if hidden.CanSeeProjects(projects) {
			return member, nil
		}
	}
	return db.Member{}, pgx.ErrNoRows
}

func (h *Handler) approvalWaiting(ctx context.Context, p db.AgentConfigProposal, task db.AgentTaskQueue) (map[string]any, error) {
	owner, err := configApprovalApprover(ctx, h.Queries, task, p)
	if err != nil {
		return nil, err
	}
	user, err := h.Queries.GetUser(ctx, owner.UserID)
	if err != nil {
		return nil, err
	}
	shared := p.SourceKind == "comment"
	waiting := map[string]any{
		"owner_name": user.Name, "can_remind": shared,
		"ask_in_issue": !shared && p.Operation.String == workspaceRepoAddOperation,
	}
	if shared {
		var next time.Time
		err = h.DB.QueryRow(ctx, `SELECT reminder_next_at FROM agent_config_proposal
			WHERE id = $1 AND reminder_next_at > clock_timestamp()`, p.ID).Scan(&next)
		if err == nil {
			waiting["next_at"] = next
		} else if !errors.Is(err, pgx.ErrNoRows) {
			return nil, err
		}
	}
	return waiting, nil
}

func (h *Handler) RemindConfigApproval(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	const missing = "configuration proposal not found"
	const failed = "could not send the reminder"
	member, ok := h.requireWorkspaceMember(w, r, workspaceIDFromURL(r, "id"), missing)
	if !ok {
		return
	}
	if !middleware.IsPrimaryLoginSession(r.Context()) || canPreviewConfigApproval(r, member) {
		writeError(w, http.StatusForbidden, "only a signed-in non-owner can send reminders")
		return
	}
	id, ok := parseUUIDOrBadRequest(w, chi.URLParam(r, "proposalId"), "proposal id")
	if !ok {
		return
	}
	ctx := r.Context()
	tx, err := h.TxStarter.Begin(ctx)
	if err != nil {
		writeError(w, http.StatusInternalServerError, failed)
		return
	}
	defer tx.Rollback(ctx)
	q := h.Queries.WithTx(tx)
	// Decisions take the workspace lock first, then lock the source.
	if _, err := q.LockWorkspaceForRepoApproval(ctx, member.WorkspaceID); err != nil {
		writeError(w, http.StatusInternalServerError, failed)
		return
	}
	member, err = q.GetMemberForUpdate(ctx, member.ID)
	if err != nil || canPreviewConfigApproval(r, member) {
		writeError(w, http.StatusForbidden, "only a signed-in non-owner can send reminders")
		return
	}
	p, err := q.GetConfigApproval(ctx, db.GetConfigApprovalParams{ID: id, WorkspaceID: member.WorkspaceID})
	if !errors.Is(err, pgx.ErrNoRows) && err != nil {
		writeError(w, http.StatusInternalServerError, failed)
		return
	}
	if err != nil || !configApprovalSupportsWaiting(p) || p.SourceKind != "comment" {
		writeError(w, http.StatusNotFound, missing)
		return
	}
	if err := lockConfigApprovalSource(ctx, tx, p); err != nil {
		writeError(w, http.StatusInternalServerError, failed)
		return
	}
	task, ok := reviewConfigApprovalSource(w, r, q, tx, p, member, true, missing)
	if !ok {
		return
	}
	status, _, err := configApprovalState(ctx, q, p, false, configApprovalGeneration())
	if err != nil {
		writeError(w, http.StatusInternalServerError, failed)
		return
	}
	if status != "pending" {
		writeError(w, http.StatusConflict, "the request is no longer pending")
		return
	}
	owner, err := configApprovalApprover(ctx, q, task, p)
	if err != nil {
		writeError(w, http.StatusConflict, "no workspace owner can open the issue")
		return
	}
	var next time.Time
	err = tx.QueryRow(ctx, `UPDATE agent_config_proposal
		SET reminder_next_at = clock_timestamp() + interval '24 hours'
		WHERE id = $1 AND (reminder_next_at IS NULL OR reminder_next_at <= clock_timestamp())
		RETURNING reminder_next_at`, p.ID).Scan(&next)
	if errors.Is(err, pgx.ErrNoRows) {
		if err = tx.QueryRow(ctx, `SELECT reminder_next_at FROM agent_config_proposal WHERE id = $1`, p.ID).Scan(&next); err == nil {
			writeJSON(w, http.StatusOK, map[string]any{"sent": false, "next_at": next})
			return
		}
	}
	if err != nil {
		writeError(w, http.StatusInternalServerError, failed)
		return
	}
	details, _ := json.Marshal(map[string]string{"proposal_id": uuidToString(p.ID), "comment_id": uuidToString(p.SourceID)})
	var notices inbox.Deferred
	_, inserted, err := inbox.Deliver(ctx, q, &notices, inbox.Notification{Params: db.CreateInboxItemParams{
		WorkspaceID: p.WorkspaceID, RecipientType: string(publicapiv1.ActorMember), RecipientID: owner.UserID,
		IssueID: task.IssueID, Type: inbox.TypeConfigApprovalRequested, Severity: "attention",
		Title: "Configuration approval reminder", Details: details,
	}})
	if err != nil || !inserted || tx.Commit(ctx) != nil {
		writeError(w, http.StatusInternalServerError, failed)
		return
	}
	notices.Flush(h.Bus)
	writeJSON(w, http.StatusOK, map[string]any{"sent": true, "next_at": next})
}
