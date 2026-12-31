package handler

import (
	"errors"
	"net/http"

	"github.com/go-chi/chi/v5"
	"github.com/jackc/pgx/v5"
	db "github.com/multica-ai/multica/server/pkg/db/generated"
)

func (h *Handler) GetIssueProviderRefusal(w http.ResponseWriter, r *http.Request) {
	issue, ok := h.loadIssueForUser(w, r, chi.URLParam(r, "id"))
	if !ok {
		return
	}
	taskID, err := h.Queries.GetIssueProviderRefusal(r.Context(), issue.ID)
	if errors.Is(err, pgx.ErrNoRows) {
		writeJSON(w, http.StatusOK, map[string]bool{"held": false})
		return
	}
	if err != nil {
		writeError(w, http.StatusInternalServerError, "failed to load provider safety hold")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"held": true, "reason": "provider_safety_refusal", "task_id": uuidToString(taskID)})
}

func (h *Handler) ReleaseIssueProviderRefusal(w http.ResponseWriter, r *http.Request) {
	issue, ok := h.loadIssueForUser(w, r, chi.URLParam(r, "id"))
	if !ok {
		return
	}
	taskID, ok := parseUUIDOrBadRequest(w, chi.URLParam(r, "taskId"), "task ID")
	if !ok {
		return
	}
	n, err := h.Queries.ReleaseIssueProviderRefusal(r.Context(), db.ReleaseIssueProviderRefusalParams{IssueID: issue.ID, TaskID: taskID})
	if err != nil {
		writeError(w, http.StatusInternalServerError, "failed to release provider safety hold")
		return
	}
	if n == 0 {
		writeError(w, http.StatusConflict, "provider safety hold changed; refresh the issue hold first")
		return
	}
	w.WriteHeader(http.StatusNoContent)
}
