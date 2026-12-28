package handler

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	db "github.com/multica-ai/multica/server/pkg/db/generated"
)

// PreviewStep is one thing done on a preview and what came of it.
type PreviewStep struct {
	Action   string `json:"action"`
	Expected string `json:"expected"`
	Observed string `json:"observed"`
	Passed   *bool  `json:"passed"`
}

type PreviewProofResponse struct {
	ID             string        `json:"id"`
	IssueID        string        `json:"issue_id"`
	PullRequestID  string        `json:"pull_request_id"`
	PullRequestURL string        `json:"pull_request_url"`
	HeadSHA        string        `json:"head_sha"`
	PreviewURL     string        `json:"preview_url"`
	Steps          []PreviewStep `json:"steps"`
	AttachmentIDs  []string      `json:"attachment_ids"`
	WriterType     string        `json:"writer_type"`
	WriterID       string        `json:"writer_id"`
	TaskID         *string       `json:"task_id"`
	CreatedAt      string        `json:"created_at"`
}

func previewProofResponse(p db.PreviewProof) PreviewProofResponse {
	out := PreviewProofResponse{
		ID: uuidToString(p.ID), IssueID: uuidToString(p.IssueID),
		PullRequestID: uuidToString(p.PullRequestID), PullRequestURL: p.PullRequestUrl,
		HeadSHA: p.HeadSha, PreviewURL: p.PreviewUrl, Steps: []PreviewStep{}, AttachmentIDs: []string{},
		WriterType: p.WriterType, WriterID: uuidToString(p.WriterID), TaskID: uuidToPtr(p.TaskID),
		CreatedAt: p.CreatedAt.Time.UTC().Format(time.RFC3339Nano),
	}
	_ = json.Unmarshal(p.Steps, &out.Steps) // written by CreatePreviewProof from the same type
	for _, id := range p.AttachmentIds {
		out.AttachmentIDs = append(out.AttachmentIDs, uuidToString(id))
	}
	return out
}

// ListPreviewProofs (GET /api/issues/{id}/preview-proofs) returns them oldest first.
func (h *Handler) ListPreviewProofs(w http.ResponseWriter, r *http.Request) {
	issue, ok := h.loadIssueForUser(w, r, chi.URLParam(r, "id"))
	if !ok {
		return
	}
	rows, err := h.Queries.ListPreviewProofsByIssue(r.Context(), db.ListPreviewProofsByIssueParams{IssueID: issue.ID, WorkspaceID: issue.WorkspaceID})
	if err != nil {
		writeError(w, http.StatusInternalServerError, "failed to list preview proofs")
		return
	}
	out := make([]PreviewProofResponse, 0, len(rows))
	for _, row := range rows {
		out = append(out, previewProofResponse(row))
	}
	writeJSON(w, http.StatusOK, map[string]any{"preview_proofs": out})
}

// CreatePreviewProof (POST /api/issues/{id}/preview-proofs) records that the
// caller operated a preview of a linked, open pull request at its current head.
// The server names the writer and the time; a body that tries to is refused.
// The record does not gate anything, and the server does not observe the preview.
func (h *Handler) CreatePreviewProof(w http.ResponseWriter, r *http.Request) {
	issue, ok := h.loadIssueForUser(w, r, chi.URLParam(r, "id"))
	if !ok {
		return
	}
	userID, ok := requireUserID(w, r)
	if !ok {
		return
	}
	var req struct {
		PullRequest   string        `json:"pull_request"` // ID or URL of a linked pull request
		HeadSHA       string        `json:"head_sha"`
		PreviewURL    string        `json:"preview_url"`
		Steps         []PreviewStep `json:"steps"`
		AttachmentIDs []string      `json:"attachment_ids"`
	}
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 256<<10))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "body must be {pull_request, head_sha, preview_url, steps, attachment_ids}; the server records the writer and time: "+err.Error())
		return
	}
	if u, err := url.Parse(req.PreviewURL); err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		writeError(w, http.StatusBadRequest, "preview_url must be an http or https URL")
		return
	}
	if len(req.Steps) == 0 || slices.ContainsFunc(req.Steps, func(s PreviewStep) bool {
		return strings.TrimSpace(s.Action) == "" || strings.TrimSpace(s.Expected) == "" || strings.TrimSpace(s.Observed) == "" || s.Passed == nil
	}) {
		writeError(w, http.StatusBadRequest, "steps must list at least one step, each with action, expected, observed and passed")
		return
	}
	attachmentIDs, ok := parseUUIDSliceOrBadRequest(w, req.AttachmentIDs, "attachment_ids")
	if !ok {
		return
	}
	prID, prURL, head, state, err := h.linkedPullRequest(r.Context(), issue.ID, req.PullRequest)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		writeError(w, http.StatusUnprocessableEntity, "pull request is not linked to this issue")
		return
	case err != nil:
		writeError(w, http.StatusInternalServerError, "failed to load pull requests")
		return
	case state != "open" && state != "draft":
		writeError(w, http.StatusUnprocessableEntity, "pull request is not open: it is "+state)
		return
	case head == "" || req.HeadSHA != head:
		writeError(w, http.StatusUnprocessableEntity, "head_sha is not the pull request's current head "+head+"; try the preview of that commit")
		return
	}
	attachments, err := h.Queries.ListAttachmentsByIDs(r.Context(), db.ListAttachmentsByIDsParams{AttachmentIds: attachmentIDs, WorkspaceID: issue.WorkspaceID})
	if err != nil {
		writeError(w, http.StatusInternalServerError, "failed to load attachments")
		return
	}
	found, video := map[pgtype.UUID]bool{}, false
	for _, a := range attachments {
		if a.IssueID == issue.ID {
			found[a.ID] = true
			video = video || strings.HasPrefix(a.ContentType, "video/")
		}
	}
	if slices.ContainsFunc(attachmentIDs, func(id pgtype.UUID) bool { return !found[id] }) {
		writeError(w, http.StatusUnprocessableEntity, "every attachment must be an attachment of this issue")
		return
	}
	if !video {
		writeError(w, http.StatusUnprocessableEntity, "at least one attachment must be a video; screenshots do not count")
		return
	}

	writerType, writerID := h.resolveActor(r, userID, uuidToString(issue.WorkspaceID))
	writer, ok := parseUUIDOrBadRequest(w, writerID, "writer")
	if !ok {
		return
	}
	var taskID pgtype.UUID
	if writerType == "agent" {
		if taskID, ok = parseUUIDOrBadRequest(w, r.Header.Get("X-Task-ID"), "task"); !ok {
			return
		}
	}
	steps, err := json.Marshal(req.Steps)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "failed to record preview proof")
		return
	}
	row, err := h.Queries.CreatePreviewProof(r.Context(), db.CreatePreviewProofParams{
		IssueID: issue.ID, WorkspaceID: issue.WorkspaceID, PullRequestID: prID, PullRequestUrl: prURL,
		HeadSha: head, PreviewUrl: req.PreviewURL, Steps: steps, AttachmentIds: attachmentIDs,
		WriterType: writerType, WriterID: writer, TaskID: taskID,
	})
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		writeError(w, http.StatusNotFound, "issue not found")
	case err != nil:
		writeError(w, http.StatusInternalServerError, "failed to record preview proof")
	default:
		writeJSON(w, http.StatusCreated, previewProofResponse(row))
	}
}

// linkedPullRequest finds ref (ID or URL) among the issue's GitHub and
// self-hosted pull requests, or returns pgx.ErrNoRows.
func (h *Handler) linkedPullRequest(ctx context.Context, issueID pgtype.UUID, ref string) (id pgtype.UUID, prURL, head, state string, err error) {
	prs, err := h.Queries.ListPullRequestsByIssue(ctx, issueID)
	if err != nil {
		return id, "", "", "", err
	}
	for _, pr := range prs {
		if ref == pr.HtmlUrl || ref == uuidToString(pr.ID) {
			return pr.ID, pr.HtmlUrl, pr.HeadSha, pr.State, nil
		}
	}
	vcs, err := h.Queries.ListVCSPullRequestsByIssue(ctx, issueID)
	if err != nil {
		return id, "", "", "", err
	}
	for _, pr := range vcs {
		if ref == pr.HtmlUrl || ref == uuidToString(pr.ID) {
			return pr.ID, pr.HtmlUrl, pr.HeadSha, pr.State, nil
		}
	}
	return id, "", "", "", pgx.ErrNoRows
}
