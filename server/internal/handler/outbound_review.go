package handler

import (
	"net/http"

	"github.com/go-chi/chi/v5"
)

// ReviewOutbound accepts only a reference to server-held text and destination.
func (h *Handler) ReviewOutbound(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	member, _, ok := h.configApprovalOwner(w, r)
	if !ok {
		return
	}
	task, ok := parseUUIDOrBadRequest(w, chi.URLParam(r, "taskID"), "task id")
	if !ok {
		return
	}
	review, ok := parseUUIDOrBadRequest(w, chi.URLParam(r, "reviewID"), "review id")
	if !ok {
		return
	}
	const missing = "outbound review unavailable"
	if h.DiscordOutbound == nil {
		writeError(w, http.StatusNotFound, missing)
		return
	}
	send := r.Method == http.MethodPost
	card, err := h.DiscordOutbound.Review(r.Context(), member.WorkspaceID, task, review, send)
	if err != nil {
		writeError(w, http.StatusConflict, missing)
		return
	}
	if send {
		w.WriteHeader(http.StatusNoContent)
		return
	}
	writeJSON(w, http.StatusOK, card)
}
