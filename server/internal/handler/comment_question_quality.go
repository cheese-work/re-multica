package handler

import (
	"fmt"
	"net/http"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5/pgtype"

	"github.com/multica-ai/multica/server/internal/agentquestion"
	"github.com/multica-ai/multica/server/internal/util"
	db "github.com/multica-ai/multica/server/pkg/db/generated"
)

func (h *Handler) refuseIncompleteQuestion(w http.ResponseWriter, r *http.Request, issue db.Issue, authorID string, q *agentquestion.Payload, ids []pgtype.UUID) bool {
	if q == nil || h.askGuardMode(r, issue.WorkspaceID) != util.AskGuardBlock {
		return false
	}
	var missing []string
	require := func(value, field string) {
		if strings.TrimSpace(value) == "" {
			missing = append(missing, field)
		}
	}
	var uploads []db.Attachment
	if len(ids) > 0 {
		var err error
		uploads, err = h.Queries.ListAttachmentsByIDs(r.Context(), db.ListAttachmentsByIDsParams{WorkspaceID: issue.WorkspaceID, AttachmentIds: ids})
		if err != nil {
			writeError(w, http.StatusInternalServerError, "failed to load question attachments")
			return true
		}
	}
	uploader := parseUUID(authorID)
	details := agentquestion.Details{}
	if q.Details != nil {
		details = *q.Details
	}
	switch q.Gate {
	case "preview":
		if !slices.ContainsFunc(uploads, func(a db.Attachment) bool {
			return strings.HasPrefix(a.ContentType, "image/") && !a.CommentID.Valid && !a.SourceContextID.Valid &&
				(a.IssueID == issue.ID || !a.IssueID.Valid && !a.ChatSessionID.Valid && !a.ChatMessageID.Valid &&
					!a.TaskID.Valid && a.UploaderType == "agent" && a.UploaderID == uploader)
		}) {
			missing = append(missing, "image attachment (--attachment)")
		}
		require(details.ChangeSummary, "details.change_summary")
		require(details.WeakPoint, "details.weak_point")
	case "design", "product", "permissions", "access", "secrets":
		if q.Gate != "design" && q.Gate != "product" {
			require(details.PermissionNeed, "details.permission_need")
			require(details.PermissionRisk, "details.permission_risk")
			require(details.WithoutPermission, "details.without_permission")
		}
		for i, question := range q.Questions {
			recommended := 0
			for j, option := range question.Options {
				if q.Gate == "design" || q.Gate == "product" {
					at := fmt.Sprintf("questions[%d].options[%d]", i, j)
					require(option.Description, at+".description")
					require(option.WeakPoint, at+".weak_point")
				}
				if option.Recommended {
					recommended++
				}
			}
			if recommended != 1 {
				missing = append(missing, fmt.Sprintf("questions[%d]: mark exactly one option with recommended=true", i))
			}
		}
	}
	if len(missing) == 0 {
		return false
	}
	if len(uploads) > 0 {
		// Only discard this agent's still-unbound uploads. The same lock used
		// for adoption keeps a concurrent successful comment's files intact.
		urls, err := wakeupWrite(h, r, func(tx *db.Queries) ([]string, error) {
			ctx := r.Context()
			locked, err := tx.LockUnboundAttachmentsForCommentLink(ctx, db.LockUnboundAttachmentsForCommentLinkParams{
				WorkspaceID: issue.WorkspaceID, AttachmentIds: ids, UploaderType: "agent", UploaderID: uploader,
			})
			if err != nil {
				return nil, err
			}
			var urls []string
			for _, upload := range uploads {
				if !slices.Contains(locked, upload.ID) {
					continue
				}
				if _, err := tx.DeleteAttachment(ctx, db.DeleteAttachmentParams{ID: upload.ID, WorkspaceID: issue.WorkspaceID}); err != nil {
					return nil, err
				}
				urls = append(urls, upload.Url)
			}
			return urls, nil
		})
		if err != nil {
			writeError(w, http.StatusInternalServerError, "failed to discard refused question uploads")
			return true
		}
		h.deleteS3Objects(r.Context(), urls)
	}
	writeError(w, http.StatusUnprocessableEntity, "Incomplete "+q.Gate+" question card. Fix: "+strings.Join(missing, "; ")+".")
	return true
}

func (h *Handler) addUIComparisonEvidence(w http.ResponseWriter, r *http.Request, issue db.Issue, authorID string, q *agentquestion.Payload, ids []pgtype.UUID) bool {
	comparison := q.UIComparison
	uploads, err := h.Queries.ListAttachmentsByIDs(r.Context(), db.ListAttachmentsByIDsParams{WorkspaceID: issue.WorkspaceID, AttachmentIds: ids})
	if err != nil {
		writeError(w, http.StatusInternalServerError, "failed to load comparison attachments")
		return false
	}
	find := func(filename string) string {
		var target string
		for _, a := range uploads {
			if a.Filename != filename || a.ContentType != "image/png" || !a.Width.Valid || int(a.Width.Int32) != comparison.Width ||
				a.CommentID.Valid || a.SourceContextID.Valid ||
				(a.IssueID != issue.ID && (a.IssueID.Valid || a.ChatSessionID.Valid || a.ChatMessageID.Valid ||
					a.TaskID.Valid || a.DocID.Valid || a.UploaderType != "agent" || uuidToString(a.UploaderID) != authorID)) {
				continue
			}
			if target != "" {
				return ""
			}
			target = h.buildMarkdownURL(a, uuidToString(a.ID))
		}
		return target
	}
	draft := find(comparison.DraftScreenshot)
	var current string
	if !comparison.NewPage {
		current = find(comparison.CurrentPage.Screenshot)
	}
	if draft == "" || (!comparison.NewPage && current == "") {
		writeError(w, http.StatusBadRequest, "ui_comparison: attach the named draft and current-page PNGs at the declared width")
		return false
	}
	q.Text = strings.TrimSpace(q.Text + "\n\n" + comparison.EvidenceText(current, draft))
	return true
}
