package handler

import (
	"context"
	"encoding/json"
	"log/slog"
	"strconv"
	"strings"

	"github.com/jackc/pgx/v5/pgtype"
	"github.com/multica-ai/multica/server/internal/featureflags"
	"github.com/multica-ai/multica/server/internal/fieldlimit"
	"github.com/multica-ai/multica/server/internal/projectaccess"
	"github.com/multica-ai/multica/server/internal/service"
	"github.com/multica-ai/multica/server/internal/util"
	db "github.com/multica-ai/multica/server/pkg/db/generated"
	"github.com/multica-ai/multica/server/pkg/dbid"
	"github.com/multica-ai/multica/server/pkg/featureflag"
	"github.com/multica-ai/multica/server/pkg/protocol"
)

// githubFeedbackSource marks a comment mirrored from a linked PR (label "<kind> <login> <item URL#GitHub anchor>").
const githubFeedbackSource = "github"

type ghFeedbackItem struct {
	ID          int64
	Body, State string
	SubmittedAt string `json:"submitted_at"`
	CreatedAt   string `json:"created_at"`
	User        struct {
		ID          int64
		Login, Type string
	}
}
type ghFeedbackPayload struct {
	Action          string
	Review, Comment *ghFeedbackItem
	PullRequest     *struct{ Number int32 } `json:"pull_request"`
	Issue           *struct {
		Number      int32
		PullRequest json.RawMessage `json:"pull_request"`
	}
	Repository struct {
		Name  string
		Owner struct{ Login string }
	}
	Installation struct{ ID int64 }
}

// parseGitHubFeedback skips edits, deletions, dismissals, bots, plain-issue comments and empty "commented" reviews.
func parseGitHubFeedback(event string, p *ghFeedbackPayload) (kind string, pr int32, anchor string, item *ghFeedbackItem) {
	switch {
	case event == "pull_request_review" && p.Action == "submitted" && p.Review != nil && p.PullRequest != nil:
		item, pr, kind, anchor = p.Review, p.PullRequest.Number, strings.ToLower(p.Review.State), "pullrequestreview-"
		if kind == "commented" && strings.TrimSpace(item.Body) != "" {
			kind = "review_comment"
		} else if kind != "approved" && kind != "changes_requested" {
			return "", 0, "", nil
		}
	case event == "pull_request_review_comment" && p.Action == "created" && p.Comment != nil && p.PullRequest != nil:
		item, pr, kind, anchor = p.Comment, p.PullRequest.Number, "review_comment", "discussion_r"
	case event == "issue_comment" && p.Action == "created" && p.Comment != nil && p.Issue != nil && len(p.Issue.PullRequest) > len("null"):
		item, pr, kind, anchor = p.Comment, p.Issue.Number, "pr_comment", "issuecomment-"
	default:
		return "", 0, "", nil
	}
	if item.ID <= 0 || pr <= 0 || item.User.Login == "" || strings.ContainsAny(item.User.Login, " \t\r\n\x00") || strings.EqualFold(item.User.Type, "Bot") {
		return "", 0, "", nil
	}
	return kind, pr, anchor + strconv.FormatInt(item.ID, 10), item
}

// handleGitHubFeedbackEvent mirrors it onto each linked issue in every bound workspace.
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
	at := parseGHTime(coalesce(item.SubmittedAt, item.CreatedAt)) // GitHub's time orders late deliveries
	content := sanitizeNullBytes(item.Body)
	for prev := ""; prev != content; { // neutralize mention links, nested ones one layer per pass
		prev, content = content, util.MentionRe.ReplaceAllString(content, "@$1")
	}
	content = fieldlimit.TruncateCommentContent(content)
	for _, inst := range insts {
		ws, err := h.Queries.GetWorkspace(ctx, inst.WorkspaceID)
		// Off by default: mirrored text is untrusted and still reaches agent reads, wakeups and plugins.
		if err != nil || !githubFeaturesEnabled(ws) || !h.FeatureFlags.IsEnabled(featureflag.WithEvalContext(ctx, featureflag.EvalContext{WorkspaceID: uuidToString(ws.ID)}), featureflags.GitHubPRFeedback, false) {
			continue
		}
		pr, err := h.Queries.GetGitHubPullRequest(ctx, db.GetGitHubPullRequestParams{WorkspaceID: ws.ID, RepoOwner: p.Repository.Owner.Login, RepoName: p.Repository.Name, PrNumber: number})
		if err != nil || pr.InstallationID != p.Installation.ID {
			continue
		}
		issueIDs, err := h.Queries.ListIssueIDsForPullRequest(ctx, pr.ID)
		if err != nil || len(issueIDs) == 0 {
			continue
		}
		authorType, authorID := "system", pgtype.UUID{Valid: true}
		memberID, hidden := pgtype.UUID{}, projectaccess.Hidden{} // member: exactly one in THIS workspace verified the account
		if err := h.DB.QueryRow(ctx, `SELECT CASE WHEN count(*) = 1 THEN (array_agg(u.id))[1] END FROM member m JOIN "user" u ON u.id = m.user_id
			WHERE m.workspace_id = $1 AND u.github_user_id = $2 AND $2 > 0 AND u.deleted_at IS NULL`, ws.ID, item.User.ID).Scan(&memberID); err == nil && memberID.Valid {
			authorType, authorID = "member", memberID
			if hidden, err = projectaccess.ForPrincipals(ctx, h.Queries, ws.ID, memberID); err != nil {
				continue // fail closed rather than guess what the member may see
			}
		}
		label := kind + " " + item.User.Login + " " + strings.TrimRight(pr.HtmlUrl, "/") + "#" + anchor
		for _, issueID := range issueIDs {
			if err := h.createGitHubFeedbackComment(ctx, "#"+anchor, at, hidden, db.CreateCommentParams{
				ID: dbid.NewV7(), IssueID: issueID, WorkspaceID: ws.ID, AuthorType: authorType, AuthorID: authorID,
				Content: content, Type: "comment", ActorSource: pgtype.Text{String: githubFeedbackSource, Valid: true},
				ActorSourceLabel: pgtype.Text{String: label, Valid: true},
			}); err != nil {
				slog.Warn("github: mirror feedback failed", "issue_id", uuidToString(issueID), "anchor", anchor, "err", err)
			}
		}
	}
}

// createGitHubFeedbackComment writes once per issue and item at GitHub's time (capped at now), skipping triggers.
func (h *Handler) createGitHubFeedbackComment(ctx context.Context, anchor string, at pgtype.Timestamptz, hidden projectaccess.Hidden, params db.CreateCommentParams) error {
	issue, err := h.Queries.GetIssueInWorkspace(ctx, db.GetIssueInWorkspaceParams{ID: params.IssueID, WorkspaceID: params.WorkspaceID})
	if err != nil {
		return err
	}
	if !hidden.CanSeeProject(issue.ProjectID) {
		params.AuthorType, params.AuthorID = "system", pgtype.UUID{Valid: true}
	}
	tx, err := h.TxStarter.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	// The receipt outlives a deleted mirror for longer than GitHub's redelivery window and serializes duplicates.
	qtx := h.Queries.WithTx(tx)
	if n, err := qtx.ClaimCommentIdempotencyReceipt(ctx, db.ClaimCommentIdempotencyReceiptParams{WorkspaceID: issue.WorkspaceID,
		ActorType: githubFeedbackSource, ActorID: issue.ID, IdempotencyKey: githubFeedbackSource + anchor, IssueID: issue.ID,
		CommentID: params.ID, RequestFingerprint: []byte(anchor)}); err != nil || n == 0 {
		return err
	}
	created, err := qtx.CreateComment(ctx, params)
	if err != nil {
		return err
	}
	c := created.Comment() // LEAST ignores a NULL time, so a missing GitHub time keeps now
	if err := tx.QueryRow(ctx, `UPDATE comment SET created_at = LEAST($2, created_at), updated_at = LEAST($2, created_at) WHERE id = $1 RETURNING created_at, updated_at`, c.ID, at).Scan(&c.CreatedAt, &c.UpdatedAt); err != nil {
		return err
	}
	if err := tx.Commit(ctx); err != nil {
		return err
	}
	actorID := ""
	if params.AuthorType == "member" {
		actorID = uuidToString(params.AuthorID)
	}
	payload := map[string]any{"comment": commentToResponse(c, nil, nil), "issue_title": issue.Title,
		"issue_assignee_type": textToPtr(issue.AssigneeType), "issue_assignee_id": uuidToPtr(issue.AssigneeID),
		"issue_status": issue.Status, "issue_revision": created.IssueRevision}
	service.AddCommentIssueTouch(payload, created.IssueUpdatedAt, created.IssueLastActivityAt)
	h.publish(protocol.EventCommentCreated, uuidToString(issue.WorkspaceID), params.AuthorType, actorID, payload)
	return nil
}
