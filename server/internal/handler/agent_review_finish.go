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

var (
	reviewVerdictLine = regexp.MustCompile(`^\s*(?:[-#]+\s+)?(?:ReviewMan(?: \([^)]*\))?\s*[:·]\s*|[[:alnum:]_-]+(?: \([^)]*\))? reviewed [a-f0-9]{7,40}\s*:\s*|[Vv]erdict:\s*)?(PASS|CHANGES NEEDED)(?:\s*(?:$|[.,:!–—·(])|\s+(?:on|for|at|cho|tại|[a-f0-9]{7,40})\b)`)
	reviewHeadPrefix  = regexp.MustCompile(`\b[a-f0-9]{7,40}\b`)
	reviewBaseSHA     = regexp.MustCompile(`(?i)\bbase(?:\s+sha)?[\s:=]+[a-f0-9]{7,40}\b`)
	reviewLink        = regexp.MustCompile(`https://[^[:space:]<>()\[\]"'\x60*]+`)
	reviewMention     = regexp.MustCompile(`\[[^\]\n]*\]\(mention://[^)\s]+\)`)
	reviewMarkup      = strings.NewReplacer("**", "", "__", "", "`", "")
)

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
		for line := range strings.SplitSeq(message, "\n") {
			line = reviewMarkup.Replace(reviewMention.ReplaceAllString(reviewLink.ReplaceAllString(line, ""), ""))
			match := reviewVerdictLine.FindStringSubmatch(line)
			if match == nil {
				continue
			}
			if reviewVerdictMatchesPR(message, line, prURL, head) {
				return match[1]
			}
			break
		}
	}
	return ""
}

func reviewVerdictMatchesPR(message, line, prURL, head string) bool {
	// A head on the verdict line takes precedence over links in the message.
	// An explicitly labeled base SHA is not evidence of the reviewed head.
	prefixes := reviewHeadPrefix.FindAllString(reviewBaseSHA.ReplaceAllString(line, ""), -1)
	for _, prefix := range prefixes {
		if !strings.HasPrefix(head, prefix) {
			return false
		}
	}
	if len(prefixes) > 0 {
		return true
	}
	for _, link := range reviewLink.FindAllString(message, -1) {
		url, _, _ := strings.Cut(link, "#")
		if strings.TrimRight(url, ".,;!?") == prURL {
			return true
		}
	}
	return false
}
