package handler

import (
	"net/http"

	"github.com/go-chi/chi/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/multica-ai/multica/server/internal/capability"
	db "github.com/multica-ai/multica/server/pkg/db/generated"
)

// DeclineRepoAddApproval closes a pending proposal without changing configuration.
func (h *Handler) DeclineRepoAddApproval(w http.ResponseWriter, r *http.Request) {
	member, _, generation, ok := h.authorizeConfigApproval(w, r)
	if !ok {
		return
	}
	id, ok := parseUUIDOrBadRequest(w, chi.URLParam(r, "proposalId"), "proposal id")
	if !ok {
		return
	}
	ctx := r.Context()
	tx, err := h.TxStarter.Begin(ctx)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "failed to decline repository proposal")
		return
	}
	defer tx.Rollback(ctx)
	q := h.Queries.WithTx(tx)
	if _, err := q.LockWorkspaceForRepoApproval(ctx, member.WorkspaceID); err != nil {
		if isNotFound(err) {
			writeError(w, http.StatusNotFound, "workspace not found")
		} else {
			writeError(w, http.StatusInternalServerError, "failed to decline repository proposal")
		}
		return
	}
	member, err = q.GetMemberForUpdate(ctx, member.ID)
	if err != nil && !isNotFound(err) {
		writeError(w, http.StatusInternalServerError, "failed to check workspace membership")
		return
	}
	if err != nil || !capability.Can(member.Role, capability.WorkspaceConfigApprove, capability.Resource{Visible: true, Listed: true}) {
		writeError(w, http.StatusForbidden, "only a workspace owner can decline this change")
		return
	}
	const missing = "repository proposal not found"
	proposal, err := q.GetConfigApproval(ctx, db.GetConfigApprovalParams{WorkspaceID: member.WorkspaceID, ID: id})
	if isNotFound(err) {
		writeError(w, http.StatusNotFound, missing)
		return
	}
	if err == nil && proposal.Operation.String != workspaceRepoAddOperation && proposal.Operation.String != agentProfileOperation {
		writeError(w, http.StatusNotFound, missing)
		return
	}
	if err != nil || lockConfigApprovalSource(ctx, tx, proposal) != nil {
		writeError(w, http.StatusInternalServerError, "failed to check repository proposal source")
		return
	}
	if _, ok := reviewConfigApprovalSource(w, r, q, tx, proposal, member, true, missing); !ok {
		return
	}
	if proposal.Status != "declined" {
		changed, err := q.DeclineRepoAddApproval(ctx, db.DeclineRepoAddApprovalParams{
			ID: id, WorkspaceID: member.WorkspaceID, ApprovalGeneration: pgtype.Text{String: generation, Valid: true},
		})
		if err != nil {
			writeError(w, http.StatusInternalServerError, "failed to decline repository proposal")
			return
		}
		if changed != 1 {
			writeError(w, http.StatusConflict, "repository proposal is no longer current")
			return
		}
	}
	if err := tx.Commit(ctx); err != nil {
		writeError(w, http.StatusInternalServerError, "failed to decline repository proposal")
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, map[string]string{"id": uuidToString(id), "status": "declined"})
}
