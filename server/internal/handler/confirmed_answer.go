package handler

import (
	"net/http"

	"github.com/go-chi/chi/v5"

	db "github.com/multica-ai/multica/server/pkg/db/generated"
)

// RevokeConfirmedAnswer withdraws a kept answer. The route admits people only.
func (h *Handler) RevokeConfirmedAnswer(w http.ResponseWriter, r *http.Request) {
	commentID, ok := parseUUIDOrBadRequest(w, chi.URLParam(r, "commentId"), "comment id")
	if !ok {
		return
	}
	workspaceID := h.resolveWorkspaceID(r)
	wsUUID, ok := parseUUIDOrBadRequest(w, workspaceID, "workspace id")
	if !ok {
		return
	}
	comment, err := h.Queries.GetCommentInWorkspace(r.Context(), db.GetCommentInWorkspaceParams{ID: commentID, WorkspaceID: wsUUID})
	if err != nil {
		writeError(w, http.StatusNotFound, "comment not found")
		return
	}
	if !h.requireIssueIDVisible(w, r, workspaceID, comment.IssueID, http.StatusNotFound, "comment not found") {
		return
	}
	n, err := h.Queries.RevokeConfirmedAnswer(r.Context(), db.RevokeConfirmedAnswerParams{WorkspaceID: wsUUID, SourceCommentID: commentID})
	if err != nil {
		writeError(w, http.StatusInternalServerError, "failed to revoke the answer")
		return
	}
	if n == 0 {
		writeError(w, http.StatusNotFound, "no confirmed answer to revoke on this comment")
		return
	}
	w.WriteHeader(http.StatusNoContent)
}
