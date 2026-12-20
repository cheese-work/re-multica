package handler

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"

	"github.com/jackc/pgx/v5/pgtype"
	"github.com/multica-ai/multica/server/internal/issuestatus"
	"github.com/multica-ai/multica/server/internal/middleware"
	db "github.com/multica-ai/multica/server/pkg/db/generated"
)

// Close guard (fork S5a). A write that moves an issue into a done-category
// status is refused with 422 while an open linked PR closes the issue
// ("Closes MUL-1" in its title or body), and the issue keeps its status. The
// PR webhooks keep close_intent in step with the PR text (reconcileAutoLinks).
// Other targets, drafts, links without a closing keyword, issues without PRs
// and closed or merged PRs pass. A human workspace owner or admin may waive it
// with a reason and the PR ids they saw; the waiver is recorded as one activity
// row in the same transaction as the status write.

const closeGuardCode = "open_pull_requests"

// CloseWaiverRequest waives the close guard for one status write.
type CloseWaiverRequest struct {
	Reason         string   `json:"reason"`
	PullRequestIDs []string `json:"pull_request_ids"`
}

type closeWaiver struct {
	userID pgtype.UUID
	reason string
	seen   map[string]bool
}

type closeWaiverKey struct{}

var errCloseWaiverForbidden = errors.New("only a workspace owner or admin can close an issue with open pull requests")

// openPullRequestsError lists the open PRs that refused a done-category write.
type openPullRequestsError struct {
	prs []db.ListOpenClosingPullRequestsRow
}

func (e *openPullRequestsError) Error() string {
	urls := make([]string, 0, len(e.prs))
	for _, pr := range e.prs {
		urls = append(urls, pr.HtmlUrl)
	}
	return "this issue has open pull requests: " + strings.Join(urls, ", ") + "; merge or close them, then try again"
}

// withCloseWaiver checks who may waive before any write. The role is checked
// again inside the write's transaction.
func (h *Handler) withCloseWaiver(w http.ResponseWriter, r *http.Request, req *CloseWaiverRequest, workspaceID string) (*http.Request, bool) {
	if req == nil {
		return r, true
	}
	reason := strings.TrimSpace(req.Reason)
	if reason == "" || len(reason) > 2000 {
		writeError(w, http.StatusBadRequest, "close_waiver.reason is required, up to 2000 characters")
		return r, false
	}
	userID := requestUserID(r)
	actorType, _ := h.resolveActor(r, userID, workspaceID)
	_, taskRun := middleware.TaskRunFromContext(r.Context())
	member, err := h.getWorkspaceMember(r.Context(), userID, workspaceID)
	if actorType != "member" || taskRun || err != nil || !isWorkspaceAdmin(member) {
		writeError(w, http.StatusForbidden, errCloseWaiverForbidden.Error())
		return r, false
	}
	seen := make(map[string]bool, len(req.PullRequestIDs))
	for _, id := range req.PullRequestIDs {
		seen[id] = true
	}
	waiver := &closeWaiver{userID: member.UserID, reason: reason, seen: seen}
	return r.WithContext(context.WithValue(r.Context(), closeWaiverKey{}, waiver)), true
}

// checkCloseGuard runs inside the status write's transaction, after the issue
// row is locked, so the PR list and the role it reads are current.
func checkCloseGuard(ctx context.Context, q *db.Queries, prev db.Issue, params db.UpdateIssueParams) error {
	if !params.Status.Valid || params.Status.String == prev.Status {
		return nil
	}
	category, err := issuestatus.CategoryWithError(ctx, q, prev.WorkspaceID, params.Status.String)
	if err != nil || category != issuestatus.CategoryDone {
		return err
	}
	open, err := q.ListOpenClosingPullRequests(ctx, prev.ID)
	if err != nil || len(open) == 0 {
		return err
	}
	waiver, _ := ctx.Value(closeWaiverKey{}).(*closeWaiver)
	if waiver == nil {
		return &openPullRequestsError{prs: open}
	}
	for _, pr := range open {
		if !waiver.seen[uuidToString(pr.ID)] {
			return &openPullRequestsError{prs: open}
		}
	}
	member, err := q.GetMemberByUserAndWorkspace(ctx, db.GetMemberByUserAndWorkspaceParams{UserID: waiver.userID, WorkspaceID: prev.WorkspaceID})
	if err != nil {
		if isNotFound(err) {
			return errCloseWaiverForbidden
		}
		return err
	}
	if !isWorkspaceAdmin(member) {
		return errCloseWaiverForbidden
	}
	details, err := json.Marshal(map[string]any{
		"reason":        waiver.reason,
		"from":          prev.Status,
		"to":            params.Status.String,
		"pull_requests": closeGuardPRs(open),
	})
	if err != nil {
		return err
	}
	_, err = q.CreateActivity(ctx, db.CreateActivityParams{
		WorkspaceID: prev.WorkspaceID,
		IssueID:     prev.ID,
		ActorType:   pgtype.Text{String: "member", Valid: true},
		ActorID:     waiver.userID,
		Action:      "close_guard_waived",
		Details:     details,
	})
	return err
}

func closeGuardPRs(prs []db.ListOpenClosingPullRequestsRow) []map[string]any {
	out := make([]map[string]any, 0, len(prs))
	for _, pr := range prs {
		out = append(out, map[string]any{
			"id":       uuidToString(pr.ID),
			"provider": pr.Provider,
			"repo":     pr.RepoOwner + "/" + pr.RepoName,
			"number":   pr.PrNumber,
			"title":    pr.Title,
			"url":      pr.HtmlUrl,
		})
	}
	return out
}

// writeCloseGuardError renders a close guard refusal and reports whether err
// was one.
func writeCloseGuardError(w http.ResponseWriter, err error) bool {
	var open *openPullRequestsError
	switch {
	case errors.As(err, &open):
		writeJSON(w, http.StatusUnprocessableEntity, map[string]any{
			"error":         open.Error(),
			"code":          closeGuardCode,
			"pull_requests": closeGuardPRs(open.prs),
		})
	case errors.Is(err, errCloseWaiverForbidden):
		writeError(w, http.StatusForbidden, err.Error())
	default:
		return false
	}
	return true
}

// remapCloseGuardError lists the issues a workflow remap would move into a
// done-category status while an open PR closes them. The whole remap is
// refused.
type remapCloseGuardError struct {
	issues []remapGuardedIssue
}

type remapGuardedIssue struct {
	issue db.Issue
	prs   []db.ListOpenClosingPullRequestsRow
}

func (e *remapCloseGuardError) Error() string {
	return "issues would move to a done status while pull requests that close them are open"
}

// writeRemapCloseGuardError renders a refused remap and reports whether err
// was one. Only issues in projects the caller can see are listed and counted;
// blockers in other projects are flagged without details. A failed access
// lookup shows none.
func (h *Handler) writeRemapCloseGuardError(w http.ResponseWriter, r *http.Request, workspaceID string, err error) bool {
	var guarded *remapCloseGuardError
	if !errors.As(err, &guarded) {
		return false
	}
	canSee := func(pgtype.UUID) bool { return false }
	if hidden, err := h.hiddenProjects(r, workspaceID); err == nil {
		canSee = hidden.CanSeeProject
	}
	issues := make([]map[string]any, 0, len(guarded.issues))
	for _, g := range guarded.issues {
		if !canSee(g.issue.ProjectID) {
			continue
		}
		issues = append(issues, map[string]any{
			"issue_id":      uuidToString(g.issue.ID),
			"number":        g.issue.Number,
			"pull_requests": closeGuardPRs(g.prs),
		})
	}
	hiddenBlockers := len(issues) < len(guarded.issues)
	msg := "this change would move issues to a done status while pull requests that close them are open"
	if len(issues) > 0 {
		msg = fmt.Sprintf("%d issue(s) would move to a done status while pull requests that close them are open", len(issues))
		if hiddenBlockers {
			msg += ", and so would issues in projects you cannot see"
		}
	}
	writeJSON(w, http.StatusUnprocessableEntity, map[string]any{
		"error":           msg + "; merge or close them, or map them to another status",
		"code":            closeGuardCode,
		"issues":          issues,
		"hidden_blockers": hiddenBlockers,
	})
	return true
}
