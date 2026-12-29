package handler

import (
	"context"
	"log/slog"
	"regexp"

	"github.com/jackc/pgx/v5/pgtype"
	"github.com/yuin/goldmark/util"

	"github.com/multica-ai/multica/server/internal/agentquestion"
	db "github.com/multica-ai/multica/server/pkg/db/generated"
)

// ConfirmedAnswerData is one candidate for a run's "# Confirmed answers".
// Answer is empty when it was withdrawn, so withdrawn text never leaves the
// server.
type ConfirmedAnswerData struct {
	Repo            string `json:"repo"`
	Path            string `json:"path"`
	BlobSHA         string `json:"blob_sha"`
	Answer          string `json:"answer,omitempty"`
	SourceCommentID string `json:"source_comment_id"`
}

// claimConfirmedAnswers returns the answers about files that the issue or the
// trigger comment names, limited to repositories attached to this run and to
// source issues the run may see. A read failure only costs the block.
func (h *Handler) claimConfirmedAnswers(ctx context.Context, task db.AgentTaskQueue, workspaceID pgtype.UUID, trigger string, repos []RepoData) []ConfirmedAnswerData {
	issue, err := h.Queries.GetIssue(ctx, task.IssueID)
	if err != nil || issue.WorkspaceID != workspaceID {
		return nil
	}
	named := issue.Title + "\n" + issue.Description.String + "\n" + trigger
	// Question replies escape Markdown punctuation in paths such as order_export.go.
	named = string(util.UnescapePunctuations([]byte(named)))
	rows, err := h.Queries.ListConfirmedAnswersNamedIn(ctx, db.ListConfirmedAnswersNamedInParams{WorkspaceID: workspaceID, Named: named})
	if err != nil {
		slog.Warn("claim: confirmed answers unavailable", "issue_id", uuidToString(task.IssueID), "error", err)
		return nil
	}
	hidden, err := h.hiddenProjectsForAgentRun(ctx, workspaceID, uuidToString(task.AgentID), uuidToString(task.ID))
	if err != nil {
		slog.Warn("claim: confirmed answers unavailable", "issue_id", uuidToString(task.IssueID), "error", err)
		return nil
	}
	attached := make(map[string]string, len(repos))
	for _, repo := range repos {
		attached[agentquestion.RepoKey(repo.URL)] = repo.URL
	}
	var out []ConfirmedAnswerData
	for _, row := range rows {
		repo, ok := attached[row.ScopeRepo]
		if ok && hidden.CanSeeProject(row.ProjectID) && namesPath(named, row.ScopePath) {
			out = append(out, ConfirmedAnswerData{Repo: repo, Path: row.ScopePath, BlobSHA: row.AnchorBlobSha,
				Answer: row.Answer, SourceCommentID: uuidToString(row.SourceCommentID)})
		}
	}
	return out
}

// namesPath reports whether text holds p as a whole path, not as part of a
// longer one. A sentence may end right after it.
func namesPath(text, p string) bool {
	return regexp.MustCompile(`(^|[^\w./-])` + regexp.QuoteMeta(p) + `($|[^\w./-]|\.($|[^\w]))`).MatchString(text)
}
