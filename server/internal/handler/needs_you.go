package handler

import (
	"context"
	"net/http"
	"strconv"

	db "github.com/multica-ai/multica/server/pkg/db/generated"
)

// NeedsYouResponse is one open gate the viewer is asked to act on.
type NeedsYouResponse struct {
	Kind          string  `json:"kind"` // "question" or "review"
	ID            string  `json:"id"`   // the question comment or the pull request
	IssueID       string  `json:"issue_id"`
	Identifier    string  `json:"identifier"`
	IssueTitle    string  `json:"issue_title"`
	ParentIssueID *string `json:"parent_issue_id"`
	ParentIdent   *string `json:"parent_identifier"`
	ParentTitle   *string `json:"parent_title"`
	Summary       string  `json:"summary"`
	ReviewedSHA   string  `json:"reviewed_sha"`
	HeadSHA       string  `json:"head_sha"`
	Stale         bool    `json:"stale"`
	ReviewerLab   string  `json:"reviewer_lab"`
	EvidenceURL   string  `json:"evidence_url"`
	CreatedAt     string  `json:"created_at"`
}

// ListNeedsYou (GET /api/inbox/needs-you) is the Inbox's "Needs you" lens. It
// reads the open gates, so archiving a notification cannot hide one.
func (h *Handler) ListNeedsYou(w http.ResponseWriter, r *http.Request) {
	r, cancel := h.inboxReadRequest(r)
	defer cancel()
	userID, ok := requireUserID(w, r)
	if !ok {
		return
	}
	workspaceID := ctxWorkspaceID(r.Context())
	wsUUID, ok := parseUUIDOrBadRequest(w, workspaceID, "workspace id")
	if !ok || !h.requireInboxOwnerAccess(w, r, userID, wsUUID) {
		return
	}
	hidden, ok := h.requestInboxHiddenProjects(w, r, workspaceID)
	if !ok {
		return
	}
	rows, err := runInboxRead(r.Context(), h, "needs_you", func(ctx context.Context, q *db.Queries) ([]db.ListNeedsYouRow, error) {
		return q.ListNeedsYou(ctx, db.ListNeedsYouParams{WorkspaceID: wsUUID, UserID: parseUUID(userID), HiddenProjectIds: hidden.Param()})
	})
	if err != nil {
		writeInboxReadError(w, err, "failed to list open gates")
		return
	}

	prefix := h.getIssuePrefix(r.Context(), wsUUID)
	identifier := func(number int32) string { return prefix + "-" + strconv.Itoa(int(number)) }
	resp := make([]NeedsYouResponse, len(rows))
	for i, row := range rows {
		resp[i] = NeedsYouResponse{
			Kind: row.Kind, ID: uuidToString(row.SourceID), IssueID: uuidToString(row.IssueID),
			Identifier: identifier(row.IssueNumber), IssueTitle: row.IssueTitle,
			Summary: row.Summary, ReviewedSHA: row.ReviewedSha, HeadSHA: row.HeadSha,
			Stale:       row.ReviewedSha != row.HeadSha,
			ReviewerLab: row.ReviewerLab, EvidenceURL: row.EvidenceUrl, CreatedAt: timestampToString(row.CreatedAt),
		}
		// A parent the viewer cannot see joins as NULL.
		if row.ParentID.Valid {
			parentIdent := identifier(row.ParentNumber.Int32)
			resp[i].ParentIssueID = uuidToPtr(row.ParentID)
			resp[i].ParentIdent = &parentIdent
			resp[i].ParentTitle = &row.ParentTitle.String
		}
	}
	writeJSON(w, http.StatusOK, resp)
}
