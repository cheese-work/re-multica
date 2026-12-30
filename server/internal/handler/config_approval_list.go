package handler

import (
	"log/slog"
	"net/http"
	"slices"

	"github.com/jackc/pgx/v5/pgtype"
)

var configApprovalCardOperations = []string{agentProfileOperation, workspaceRepoAddOperation}

func hasConfigApprovalCard(operation string) bool {
	return slices.Contains(configApprovalCardOperations, operation)
}

type configApprovalLocator struct {
	ID               string `json:"id"`
	SourceID         string `json:"source_id"`
	RequesterAgentID string `json:"requester_agent_id"`
}

// ListConfigApprovals locates cards in a conversation the owner can already
// open. The individual proposal endpoint still authorizes each preview.
func (h *Handler) ListConfigApprovals(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	member, _, ok := h.configApprovalOwner(w, r)
	if !ok {
		return
	}
	wsID := uuidToString(member.WorkspaceID)
	issueID, chatID := r.URL.Query().Get("issue_id"), r.URL.Query().Get("chat_session_id")
	var issue, chat pgtype.UUID
	switch {
	case issueID != "" && chatID == "":
		row, visible := h.loadIssueForUserWithDescription(w, r, issueID, false)
		if !visible {
			return
		}
		if row.WorkspaceID != member.WorkspaceID {
			http.NotFound(w, r)
			return
		}
		issue = row.ID
	case chatID != "" && issueID == "":
		row, visible := h.gatePublicChatSessionForUser(w, r, uuidToString(member.UserID), wsID, chatID)
		if !visible {
			return
		}
		chat = row.ID
	default:
		writeError(w, http.StatusBadRequest, "choose one conversation")
		return
	}
	rows, err := h.DB.Query(r.Context(), `
SELECT p.id::text, p.source_id::text, p.requester_agent_id::text
FROM agent_config_proposal p
JOIN agent_task_queue t ON t.id = p.task_id
    AND t.agent_id = p.requester_agent_id AND t.doc_id IS NULL
JOIN agent a ON a.id = t.agent_id AND a.workspace_id = p.workspace_id
WHERE p.workspace_id = $1 AND p.operation = ANY($5::text[])
  AND (t.status <> 'cancelled' OR p.status = 'applied')
  AND ((p.source_kind = 'comment' AND t.issue_id = $2 AND t.trigger_comment_id = p.source_id
        AND EXISTS (SELECT 1 FROM comment c WHERE c.id = p.source_id AND c.issue_id = t.issue_id AND c.deleted_at IS NULL))
       OR (p.source_kind = 'chat_message' AND t.chat_session_id = $3 AND t.originator_user_id = $4
        AND EXISTS (SELECT 1 FROM chat_message m WHERE m.id = p.source_id AND m.chat_session_id = t.chat_session_id
                    AND m.task_id = t.chat_input_task_id AND m.role = 'user')))
ORDER BY p.created_at DESC, p.id DESC
LIMIT 100`, member.WorkspaceID, issue, chat, member.UserID, configApprovalCardOperations)
	if err != nil {
		slog.Error("list configuration approvals", "error", err)
		writeError(w, http.StatusInternalServerError, "failed to list configuration approvals")
		return
	}
	defer rows.Close()
	locators := make([]configApprovalLocator, 0)
	for rows.Next() {
		var locator configApprovalLocator
		if rows.Scan(&locator.ID, &locator.SourceID, &locator.RequesterAgentID) != nil {
			writeError(w, http.StatusInternalServerError, "failed to read configuration approval locator")
			return
		}
		locators = append(locators, locator)
	}
	if rows.Err() != nil {
		writeError(w, http.StatusInternalServerError, "failed to read configuration approval locators")
		return
	}
	writeJSON(w, http.StatusOK, locators)
}
