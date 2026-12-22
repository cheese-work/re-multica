package handler

import "net/http"

// ListStrandedWaitIssues is a red-phase stub for RC-312.
func (h *Handler) ListStrandedWaitIssues(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, map[string]any{"issues": []any{}})
}
