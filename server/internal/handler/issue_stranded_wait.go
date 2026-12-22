package handler

import (
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5/pgtype"

	db "github.com/multica-ai/multica/server/pkg/db/generated"
)

// Defaults for GET /api/issues/stranded (RC-312): the wait statuses a
// workflow parks issues in, and how long one may sit there untouched.
var defaultStrandedWaitStatuses = []string{"blocked", "pilot_accept", "merged"}

const defaultStrandedWaitIdle = 6 * time.Hour

// ListStrandedWaitIssues reports issues parked in a wait status that nothing
// will wake: no open typed blocker, no wakeup that can still fire, no pending
// run, and no activity for the idle window. It only reads, so a scheduler or
// digest can call it without starting a run. Query parameters:
// status (comma-separated keys) and idle (a Go duration such as 6h).
func (h *Handler) ListStrandedWaitIssues(w http.ResponseWriter, r *http.Request) {
	wsID := h.resolveWorkspaceID(r)
	wsUUID, ok := parseUUIDOrBadRequest(w, wsID, "workspace_id")
	if !ok {
		return
	}
	idle := defaultStrandedWaitIdle
	if raw := r.URL.Query().Get("idle"); raw != "" {
		d, err := time.ParseDuration(raw)
		if err != nil || d < 0 {
			writeError(w, http.StatusBadRequest, "idle must be a non-negative duration such as 6h")
			return
		}
		idle = d
	}
	statuses := defaultStrandedWaitStatuses
	if raw := r.URL.Query().Get("status"); raw != "" {
		statuses = nil
		for _, s := range strings.Split(raw, ",") {
			if s = strings.TrimSpace(s); s != "" {
				statuses = append(statuses, s)
			}
		}
	}
	hidden, ok := h.requestHiddenProjects(w, r, wsID)
	if !ok {
		return
	}
	idleBefore := time.Now().Add(-idle)
	rows, err := h.Queries.ListStrandedWaitIssues(r.Context(), db.ListStrandedWaitIssuesParams{
		WorkspaceID:      wsUUID,
		Statuses:         statuses,
		IdleBefore:       pgtype.Timestamptz{Time: idleBefore, Valid: true},
		HiddenProjectIds: hidden.Param(),
	})
	if err != nil {
		writeError(w, http.StatusInternalServerError, "failed to list stranded wait issues")
		return
	}

	type strandedIssue struct {
		ID           string  `json:"id"`
		Identifier   string  `json:"identifier"`
		Title        string  `json:"title"`
		Status       string  `json:"status"`
		AssigneeType *string `json:"assignee_type"`
		AssigneeID   *string `json:"assignee_id"`
		IdleSince    string  `json:"idle_since"`
	}
	prefix := h.getIssuePrefix(r.Context(), wsUUID)
	out := make([]strandedIssue, len(rows))
	for i, row := range rows {
		out[i] = strandedIssue{
			ID:           uuidToString(row.ID),
			Identifier:   prefix + "-" + strconv.Itoa(int(row.Number)),
			Title:        row.Title,
			Status:       row.Status,
			AssigneeType: textToPtr(row.AssigneeType),
			AssigneeID:   uuidToPtr(row.AssigneeID),
			IdleSince:    timestampToString(row.IdleSince),
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"issues":      out,
		"statuses":    statuses,
		"idle_before": idleBefore.UTC().Format(time.RFC3339),
	})
}
