package handler

import (
	"context"
	"net/http"
	"slices"

	"github.com/go-chi/chi/v5"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/multica-ai/multica/server/internal/middleware"
	"github.com/multica-ai/multica/server/internal/util"
	db "github.com/multica-ai/multica/server/pkg/db/generated"
)

type pilotIssueAccess struct {
	TaskID, IssueID, WorkspaceID pgtype.UUID
	AttachmentIDs                []pgtype.UUID
}

type pilotIssueAccessKey struct{}

func pilotIssue(ctx context.Context) *pilotIssueAccess {
	scope, _ := ctx.Value(pilotIssueAccessKey{}).(*pilotIssueAccess)
	return scope
}

func (scope *pilotIssueAccess) allowsAttachment(a db.Attachment) bool {
	return a.WorkspaceID == scope.WorkspaceID && a.IssueID == scope.IssueID &&
		!a.DocID.Valid && !a.ChatSessionID.Valid && !a.SourceContextID.Valid &&
		(a.TaskID == scope.TaskID || slices.Contains(scope.AttachmentIDs, a.ID))
}

func readPilotIssueAccess(ctx context.Context, conn db.DBTX, lock bool) (pilotIssueAccess, error) {
	query := `SELECT t.id,t.issue_id,tt.workspace_id,tt.pilot_attachment_ids
                FROM task_token tt JOIN agent_task_queue t ON t.id=tt.task_id AND t.dispatched_at=tt.pilot_dispatched_at
                JOIN agent_runtime ar ON ar.id=tt.pilot_runtime_id AND ar.pilot_generation=tt.pilot_generation
                JOIN member m ON m.user_id=tt.user_id AND m.workspace_id=tt.workspace_id
                WHERE tt.id=$1 AND tt.purpose='pilot' AND tt.expires_at > clock_timestamp()
                AND ar.owner_id=tt.user_id AND ar.workspace_id=tt.workspace_id
                AND t.status='running' AND pilot_route_allows(t,ar,$2)`
	if lock {
		query += " FOR SHARE OF tt, t, ar, m NOWAIT"
	}
	var scope pilotIssueAccess
	err := conn.QueryRow(ctx, query, middleware.PilotTaskToken(ctx), lock).
		Scan(&scope.TaskID, &scope.IssueID, &scope.WorkspaceID, &scope.AttachmentIDs)
	return scope, err
}

// Recheck the claim after storage I/O and pin it through attachment creation.
func (h *Handler) finalizePilotArtifact(ctx context.Context, params db.CreateAttachmentParams) (db.CreateAttachmentRow, error) {
	tx, err := h.beginWakeupWrite(ctx)
	if err != nil {
		return db.CreateAttachmentRow{}, err
	}
	defer tx.Rollback(ctx)
	scope, err := readPilotIssueAccess(ctx, tx, true)
	if err != nil {
		return db.CreateAttachmentRow{}, err
	}
	if scope.TaskID != params.TaskID || scope.IssueID != params.IssueID || scope.WorkspaceID != params.WorkspaceID {
		return db.CreateAttachmentRow{}, pgx.ErrNoRows
	}
	attachment, err := h.Queries.WithTx(tx).CreateAttachment(ctx, params)
	if err != nil {
		return db.CreateAttachmentRow{}, err
	}
	return attachment, tx.Commit(ctx)
}

// PilotTaskRoutes is the complete user API surface of a pilot task token.
func (h *Handler) PilotTaskRoutes() http.Handler {
	r := chi.NewRouter()
	r.NotFound(denyPilot)
	r.MethodNotAllowed(denyPilot)
	scoped := r.With(func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			scope, err := readPilotIssueAccess(r.Context(), h.DB, false)
			if err != nil {
				denyPilot(w, r)
				return
			}
			next.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), pilotIssueAccessKey{}, &scope)))
		})
	})
	issueRoute := scoped.With(func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if chi.URLParam(r, "id") != uuidToString(pilotIssue(r.Context()).IssueID) {
				denyPilot(w, r)
				return
			}
			next.ServeHTTP(w, r)
		})
	})
	issueRoute.Get("/api/issues/{id}", h.getPilotIssue)
	issueRoute.Get("/api/issues/{id}/comments", h.ListComments)
	issueRoute.Get("/api/issues/{id}/comments/idempotent", h.LookupIdempotentComment)
	issueRoute.Get("/api/issues/{id}/attachments", h.ListAttachments)
	issueRoute.Post("/api/issues/{id}/comments", h.CreateComment)
	scoped.Post("/api/upload-file", h.UploadFile)
	scoped.Get("/api/attachments/{id}", h.pilotAttachmentMetadata)
	scoped.Get("/api/attachments/{id}/download-metadata", h.pilotAttachmentMetadata)
	scoped.Get("/api/attachments/{id}/download", h.DownloadAttachment)
	return r
}

func (h *Handler) getPilotIssue(w http.ResponseWriter, r *http.Request) {
	issue, ok := h.loadIssueForUser(w, r, chi.URLParam(r, "id"))
	if !ok {
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"id": uuidToString(issue.ID), "number": issue.Number, "title": issue.Title,
		"description": issue.Description.String, "status": issue.Status, "priority": issue.Priority,
		"workspace_id": uuidToString(issue.WorkspaceID),
	})
}

func (h *Handler) pilotAttachmentMetadata(w http.ResponseWriter, r *http.Request) {
	if a, ok := h.loadAttachmentForDownload(w, r); ok {
		writeJSON(w, http.StatusOK, h.pilotAttachmentResponse(a))
	}
}

func (h *Handler) pilotAttachmentResponse(a db.Attachment) AttachmentResponse {
	resp := h.attachmentToResponse(a, attachmentURLModeStable)
	resp.URL = util.AttachmentDownloadPath(resp.ID)
	resp.MarkdownURL = resp.URL
	resp.ThumbnailURL = ""
	return resp
}
