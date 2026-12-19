package handler

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"strings"

	"github.com/jackc/pgx/v5/pgtype"
	"github.com/multica-ai/multica/server/internal/fieldlimit"
	"github.com/multica-ai/multica/server/internal/service"
	"github.com/multica-ai/multica/server/internal/util"
	db "github.com/multica-ai/multica/server/pkg/db/generated"
	"github.com/multica-ai/multica/server/pkg/dbid"
	"github.com/multica-ai/multica/server/pkg/protocol"
)

// githubFeedbackSource marks a comment mirrored from a review or comment on a
// linked GitHub PR. Only this webhook path sets it. The label is
// "<kind> <login> <item URL>"; the URL fragment is GitHub's anchor for the
// item, which encodes its source kind and ID and keys deduplication.
const githubFeedbackSource = "github"

type ghFeedbackItem struct {
	ID    int64  `json:"id"`
	Body  string `json:"body"`
	State string `json:"state"`
	User  struct {
		ID    int64  `json:"id"`
		Login string `json:"login"`
		Type  string `json:"type"`
	} `json:"user"`
}

type ghFeedbackPayload struct {
	Action      string          `json:"action"`
	Review      *ghFeedbackItem `json:"review"`
	Comment     *ghFeedbackItem `json:"comment"`
	PullRequest *struct {
		Number int32 `json:"number"`
	} `json:"pull_request"`
	Issue *struct {
		Number      int32           `json:"number"`
		PullRequest json.RawMessage `json:"pull_request"`
	} `json:"issue"`
	Repository   ghRepoRef `json:"repository"`
	Installation struct {
		ID int64 `json:"id"`
	} `json:"installation"`
}

type ghRepoRef struct {
	Name  string `json:"name"`
	Owner struct {
		Login string `json:"login"`
	} `json:"owner"`
}

// parseGitHubFeedback returns the kind, PR number, anchor and item an event
// carries. Edits, deletions, dismissals, bot authors (Multica's own App
// included) and comments on plain issues are not mirrored. An empty
// "commented" review is skipped: its inline comments arrive as their own events.
func parseGitHubFeedback(event string, p *ghFeedbackPayload) (kind string, pr int32, anchor string, item *ghFeedbackItem) {
	switch {
	case event == "pull_request_review" && p.Action == "submitted" && p.Review != nil && p.PullRequest != nil:
		kind, pr, item = strings.ToLower(p.Review.State), p.PullRequest.Number, p.Review
		anchor = fmt.Sprintf("pullrequestreview-%d", item.ID)
		if kind == "commented" && strings.TrimSpace(item.Body) != "" {
			kind = "review_comment"
		} else if kind != "approved" && kind != "changes_requested" {
			return "", 0, "", nil
		}
	case event == "pull_request_review_comment" && p.Action == "created" && p.Comment != nil && p.PullRequest != nil:
		kind, pr, item = "review_comment", p.PullRequest.Number, p.Comment
		anchor = fmt.Sprintf("discussion_r%d", item.ID)
	case event == "issue_comment" && p.Action == "created" && p.Comment != nil && p.Issue != nil &&
		len(p.Issue.PullRequest) > 0 && string(p.Issue.PullRequest) != "null":
		kind, pr, item = "pr_comment", p.Issue.Number, p.Comment
		anchor = fmt.Sprintf("issuecomment-%d", item.ID)
	default:
		return "", 0, "", nil
	}
	if item.ID <= 0 || pr <= 0 || item.User.Login == "" || strings.ContainsAny(item.User.Login, " \t\r\n") || strings.EqualFold(item.User.Type, "Bot") {
		return "", 0, "", nil
	}
	return kind, pr, anchor, item
}

// handleGitHubFeedbackEvent mirrors a PR review or comment onto each issue the
// PR is linked to, in every workspace bound to the installation.
func (h *Handler) handleGitHubFeedbackEvent(ctx context.Context, event string, body []byte) {
	var p ghFeedbackPayload
	if err := json.Unmarshal(body, &p); err != nil {
		slog.Warn("github: bad feedback payload", "event", event, "err", err)
		return
	}
	kind, number, anchor, item := parseGitHubFeedback(event, &p)
	if item == nil || p.Installation.ID == 0 {
		return
	}
	insts, err := h.Queries.ListGitHubInstallationsByInstallationID(ctx, p.Installation.ID)
	if err != nil {
		slog.Warn("github: lookup installation failed", "err", err)
		return
	}
	// A mention link in GitHub text must not notify or start anyone here.
	content := fieldlimit.TruncateCommentContent(util.MentionRe.ReplaceAllString(item.Body, "@$1"))
	for _, inst := range insts {
		ws, err := h.Queries.GetWorkspace(ctx, inst.WorkspaceID)
		if err != nil || !githubFeaturesEnabled(ws) {
			continue
		}
		pr, err := h.Queries.GetGitHubPullRequest(ctx, db.GetGitHubPullRequestParams{
			WorkspaceID: ws.ID, RepoOwner: p.Repository.Owner.Login, RepoName: p.Repository.Name, PrNumber: number,
		})
		if err != nil || pr.InstallationID != p.Installation.ID {
			continue
		}
		issueIDs, err := h.Queries.ListIssueIDsForPullRequest(ctx, pr.ID)
		if err != nil || len(issueIDs) == 0 {
			continue
		}
		// A member only when exactly one member of THIS workspace verified the
		// GitHub account. Anyone else, including a matching login, is external.
		authorType, authorID := "system", pgtype.UUID{Valid: true}
		var matches int64
		var memberID pgtype.UUID
		if err := h.DB.QueryRow(ctx, `SELECT count(*), (array_agg(u.id))[1] FROM member m JOIN "user" u ON u.id = m.user_id
			WHERE m.workspace_id = $1 AND u.github_user_id = $2 AND u.deleted_at IS NULL`,
			ws.ID, item.User.ID).Scan(&matches, &memberID); err == nil && matches == 1 && item.User.ID > 0 {
			authorType, authorID = "member", memberID
		}
		label := kind + " " + item.User.Login + " " + strings.TrimRight(pr.HtmlUrl, "/") + "#" + anchor
		for _, issueID := range issueIDs {
			if err := h.createGitHubFeedbackComment(ctx, "#"+anchor, db.CreateCommentParams{
				ID: dbid.NewV7(), IssueID: issueID, WorkspaceID: ws.ID, AuthorType: authorType, AuthorID: authorID,
				Content: content, Type: "comment",
				ActorSource:      pgtype.Text{String: githubFeedbackSource, Valid: true},
				ActorSourceLabel: pgtype.Text{String: label, Valid: true},
			}); err != nil {
				slog.Warn("github: mirror feedback failed", "issue_id", uuidToString(issueID), "anchor", anchor, "err", err)
			}
		}
	}
}

// createGitHubFeedbackComment writes the comment once per issue and GitHub
// item, skipping redeliveries. It bypasses the comment trigger pipeline, so
// mirrored text never starts an agent.
func (h *Handler) createGitHubFeedbackComment(ctx context.Context, anchor string, params db.CreateCommentParams) error {
	issue, err := h.Queries.GetIssueInWorkspace(ctx, db.GetIssueInWorkspaceParams{ID: params.IssueID, WorkspaceID: params.WorkspaceID})
	if err != nil {
		return err
	}
	tx, err := h.TxStarter.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtextextended($1, 0))`, "github-feedback:"+uuidToString(issue.ID)+anchor); err != nil {
		return err
	}
	var exists bool
	if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM comment WHERE workspace_id = $1 AND issue_id = $2
		AND actor_source = $3 AND right(actor_source_label, length($4::text)) = $4::text)`,
		issue.WorkspaceID, issue.ID, githubFeedbackSource, anchor).Scan(&exists); err != nil || exists {
		return err
	}
	created, err := h.Queries.WithTx(tx).CreateComment(ctx, params)
	if err != nil {
		return err
	}
	if err := tx.Commit(ctx); err != nil {
		return err
	}
	actorID := ""
	if params.AuthorType == "member" {
		actorID = uuidToString(params.AuthorID)
	}
	payload := map[string]any{
		"comment": commentToResponse(created.Comment(), nil, nil), "issue_title": issue.Title,
		"issue_assignee_type": textToPtr(issue.AssigneeType), "issue_assignee_id": uuidToPtr(issue.AssigneeID),
		"issue_status": issue.Status, "issue_revision": created.IssueRevision,
	}
	service.AddCommentIssueTouch(payload, created.IssueUpdatedAt, created.IssueLastActivityAt)
	h.publish(protocol.EventCommentCreated, uuidToString(issue.WorkspaceID), params.AuthorType, actorID, payload)
	return nil
}
