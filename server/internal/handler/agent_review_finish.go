package handler

import (
	"context"
	"errors"
	"log/slog"
	"regexp"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/multica-ai/multica/server/internal/featureflags"
	db "github.com/multica-ai/multica/server/pkg/db/generated"
)

var reviewSummaryVerdict = regexp.MustCompile("^(PASS|CHANGES NEEDED) on \\[.*?\\]\\((https://[^)]+)\\) at ([a-f0-9]{7,40})\\b")
var reviewFullVerdict = regexp.MustCompile(" reviewed ([a-f0-9]{40}): (PASS|CHANGES NEEDED)[[:space:].]*$")

// Check the completing run's own board summary and final output. This is an
// operational warning only: the structured record still owns the GitHub status.
func (h *Handler) warnIfReviewPassUnrecorded(ctx context.Context, task db.AgentTaskQueue, output string) {
	if !task.IssueID.Valid || !featureflags.AgentReviewStatusEnabled(ctx, h.FeatureFlags) {
		return
	}
	prs, err := h.Queries.ListPullRequestsByIssue(ctx, task.IssueID)
	if err != nil {
		slog.Warn("agent-review: could not read linked pull requests at completion", "task_id", uuidToString(task.ID), "err", err)
		return
	}
	if len(prs) == 0 {
		return
	}
	rows, err := h.DB.Query(ctx, `SELECT content FROM comment
		WHERE issue_id=$1 AND source_task_id=$2 AND author_id=$3
		  AND author_type='agent' AND deleted_at IS NULL
		ORDER BY created_at DESC, id DESC`, task.IssueID, task.ID, task.AgentID)
	if err != nil {
		slog.Warn("agent-review: could not read run verdicts at completion", "task_id", uuidToString(task.ID), "err", err)
		return
	}
	verdicts, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		slog.Warn("agent-review: could not read run verdicts at completion", "task_id", uuidToString(task.ID), "err", err)
		return
	}
	verdicts = append(verdicts, output)
	for _, pr := range prs {
		if !agentReviewSHA.MatchString(pr.HeadSha) || reportedReviewVerdict(verdicts, pr.HtmlUrl, pr.HeadSha) != "PASS" {
			continue
		}
		record, err := h.Queries.GetAgentReviewPass(ctx, db.GetAgentReviewPassParams{WorkspaceID: pr.WorkspaceID, PullRequestID: pr.ID})
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			slog.Warn("agent-review: could not check stored record at completion", "task_id", uuidToString(task.ID), "pr_id", uuidToString(pr.ID), "err", err)
			continue
		}
		if err == nil && record.TaskID == task.ID && record.HeadSha == pr.HeadSha {
			continue
		}
		slog.Warn("agent-review: PASS reported without a stored record",
			"task_id", uuidToString(task.ID), "issue_id", uuidToString(task.IssueID),
			"agent_id", uuidToString(task.AgentID), "pull_request", pr.HtmlUrl, "head_sha", pr.HeadSha)
	}
}

func reportedReviewVerdict(messages []string, prURL, head string) string {
	for _, message := range messages {
		line, _, _ := strings.Cut(strings.TrimSpace(message), "\n")
		line = strings.NewReplacer("**", "", "`", "").Replace(line)
		if m := reviewSummaryVerdict.FindStringSubmatch(line); m != nil && m[2] == prURL && strings.HasPrefix(head, m[3]) {
			return m[1]
		}
		if m := reviewFullVerdict.FindStringSubmatch(line); m != nil && m[1] == head &&
			(strings.Contains(message, prURL+")") || strings.Contains(message, prURL+"#issuecomment-")) {
			return m[2]
		}
	}
	return ""
}
