package handler

import (
	"encoding/json"
	"net/http"

	"github.com/go-chi/chi/v5"

	db "github.com/multica-ai/multica/server/pkg/db/generated"
)

// ListQuestionRefusals reads only evidence for an issue the caller can currently see.
func (h *Handler) ListQuestionRefusals(w http.ResponseWriter, r *http.Request) {
	issue, ok := h.loadIssueForUser(w, r, chi.URLParam(r, "id"))
	if !ok {
		return
	}
	after := r.URL.Query().Get("after")
	if after == "" {
		after = "00000000-0000-0000-0000-000000000000"
	}
	cursor, ok := parseUUIDOrBadRequest(w, after, "after")
	if !ok {
		return
	}
	rows, err := h.Queries.ListQuestionRefusals(r.Context(), db.ListQuestionRefusalsParams{WorkspaceID: issue.WorkspaceID, IssueID: issue.ID, AfterID: cursor})
	if err != nil {
		writeError(w, http.StatusInternalServerError, "failed to list question refusals")
		return
	}
	out := make([]map[string]any, 0, len(rows))
	for _, row := range rows {
		out = append(out, map[string]any{
			"id": uuidToString(row.ID), "issue_id": uuidToString(row.IssueID), "agent_id": uuidToString(row.AgentID),
			"task_id": uuidToPtr(row.TaskID), "created_at": row.CreatedAt.Time, "question": json.RawMessage(row.Question),
		})
	}
	writeJSON(w, http.StatusOK, map[string]any{"refusals": out})
}
