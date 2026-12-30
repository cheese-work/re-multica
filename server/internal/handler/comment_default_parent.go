package handler

import (
	"context"
	"net/url"
	"regexp"
	"strings"

	"github.com/jackc/pgx/v5/pgtype"
	db "github.com/multica-ai/multica/server/pkg/db/generated"
)

var reportLink = regexp.MustCompile(`https?://[^\s<>()\[\]"']+`)

func reportReferences(content string) map[string]bool {
	refs := make(map[string]bool)
	for _, link := range reportLink.FindAllString(content, -1) {
		link = strings.TrimRight(link, ".,;:")
		if pr, ok := normalizePullRequestURL(link); ok {
			refs[pr] = true
		} else if u, err := url.Parse(link); err == nil && strings.Contains(u.Path, "/issues/") && strings.HasPrefix(u.Fragment, "comment-") {
			refs["#"+u.Fragment] = true
		}
	}
	return refs
}

func (h *Handler) defaultReportParent(ctx context.Context, issue db.Issue, content string) *db.Comment {
	references := reportReferences(content)
	if len(references) != 1 {
		return nil
	}
	comments, err := h.Queries.ListCommentsForIssue(ctx, db.ListCommentsForIssueParams{
		IssueID: issue.ID, WorkspaceID: issue.WorkspaceID, Limit: commentProbeLimit(),
	})
	if err != nil || len(comments) > commentHardCap {
		return nil
	}

	// Rows are oldest first, so a reply inherits its parent's root. Use the
	// complete bounded history to detect ambiguity across distinct threads.
	roots := make(map[pgtype.UUID]*db.Comment, len(comments))
	var candidate *db.Comment
	for i := range comments {
		comment := &comments[i]
		root := comment
		if comment.ParentID.Valid {
			root = roots[comment.ParentID]
		}
		roots[comment.ID] = root
		if root == nil || root.DeletedAt.Valid || comment.DeletedAt.Valid || comment.AuthorType == "system" {
			continue
		}
		matched := references["#comment-"+uuidToString(comment.ID)]
		for ref := range reportReferences(comment.Content) {
			matched = matched || !strings.HasPrefix(ref, "#") && references[ref]
		}
		if matched {
			if candidate != nil && candidate.ID != root.ID {
				return nil
			}
			candidate = root
		}
	}
	return candidate
}
