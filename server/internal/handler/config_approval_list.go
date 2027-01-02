package handler

import (
	"net/http"

	"github.com/multica-ai/multica/server/internal/middleware"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
)

type configApprovalLocator struct {
	ID       string `json:"id"`
	SourceID string `json:"source_id"`
}

// ListConfigApprovals locates cards in a conversation the signed-in viewer can already open.
func (h *Handler) ListConfigApprovals(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	member, ok := h.requireWorkspaceMember(w, r, workspaceIDFromURL(r, "id"), "workspace not found")
	if !ok {
		return
	}
	if !middleware.IsPrimaryLoginSession(r.Context()) {
		writeError(w, http.StatusForbidden, "a primary login session is required")
		return
	}
	query := r.URL.Query()
	issueID, chatID := query.Get("issue_id"), query.Get("chat_session_id")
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
		row, visible := h.gatePublicChatSessionForUser(w, r, uuidToString(member.UserID), uuidToString(member.WorkspaceID), chatID)
		if !visible {
			return
		}
		chat = row.ID
	default:
		writeError(w, http.StatusBadRequest, "choose one conversation")
		return
	}
	rows, err := h.DB.Query(r.Context(), `
SELECT p.id::text, p.source_id::text
FROM agent_config_proposal p
LEFT JOIN agent_task_queue t ON t.id = p.task_id
    AND t.agent_id = p.requester_agent_id AND t.doc_id IS NULL
LEFT JOIN agent a ON a.id = t.agent_id AND a.workspace_id = p.workspace_id
WHERE p.workspace_id = $1 AND p.operation IN ($5, $6, $7, $8)
  AND ((p.source_kind = 'issue' AND p.source_id = $2 AND p.operation = $7)
    OR ((p.operation <> $7 OR (p.changes->'after' ? 'provider_limits'
          AND (p.changes->'after') - 'provider_limits'::text = '{}'::jsonb))
      AND a.id IS NOT NULL AND (t.status <> 'cancelled' OR p.status = 'applied')
      AND ((p.source_kind = 'comment' AND t.issue_id = $2 AND (t.trigger_comment_id = p.source_id OR (p.operation = $6
             AND p.changes->0 ? 'project_id'
             AND EXISTS (SELECT 1 FROM comment c WHERE c.id = p.source_id AND c.author_type='system')))
        AND EXISTS (SELECT 1 FROM comment c WHERE c.id = p.source_id AND c.issue_id = t.issue_id AND c.deleted_at IS NULL))
       OR (p.source_kind = 'chat_message' AND t.chat_session_id = $3 AND t.originator_user_id = $4
        AND EXISTS (SELECT 1 FROM chat_message m WHERE m.id = p.source_id AND m.chat_session_id = t.chat_session_id
                    AND m.task_id = t.chat_input_task_id AND m.role = 'user')))))
ORDER BY p.created_at DESC, p.id DESC LIMIT 100`, member.WorkspaceID, issue, chat, member.UserID, agentProfileOperation, workspaceRepoAddOperation, workspaceSettingsOperation, machinePauseOperation)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "failed to list configuration approvals")
		return
	}
	locators, err := pgx.CollectRows(rows, pgx.RowToStructByPos[configApprovalLocator])
	if err != nil {
		writeError(w, http.StatusInternalServerError, "failed to read configuration approvals")
		return
	}
	writeJSON(w, http.StatusOK, locators)
}
