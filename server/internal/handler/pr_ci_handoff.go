package handler

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/multica-ai/multica/server/internal/integrations/ghsnapshot"
	"github.com/multica-ai/multica/server/internal/issuestatus"
	"github.com/multica-ai/multica/server/internal/projectaccess"
	"github.com/multica-ai/multica/server/internal/service"
	db "github.com/multica-ai/multica/server/pkg/db/generated"
	"github.com/multica-ai/multica/server/pkg/protocol"
)

const (
	ciReviewStep        = "agent_review"
	ciReviewHandoffNote = "CI finished green on the current pull request head."
)

func (h *Handler) reviewIssuesForCISnapshot(ctx context.Context, prID pgtype.UUID) {
	ids, err := h.Queries.ListIssueIDsForPullRequest(ctx, prID)
	if err != nil {
		return
	}
	for _, id := range ids {
		h.tryCIReviewHandoff(ctx, id, prID)
	}
}

// A long run can outlive the stored snapshot. Request a new one in that case
// and after interruptions. The refresh callback checks that the issue is idle.
func (h *Handler) recheckCIReview(ctx context.Context, issueID pgtype.UUID, completed bool) {
	if !issueID.Valid || !h.PRRefresh.Enabled() {
		return
	}
	prs, err := h.Queries.ListPullRequestsByIssue(ctx, issueID)
	if err != nil {
		return
	}
	for _, pr := range prs {
		if pr.State != "open" && pr.State != "draft" {
			continue
		}
		if completed && pr.SnapshotHeadSha == pr.HeadSha && pr.SnapshotFetchedAt.Valid &&
			time.Since(pr.SnapshotFetchedAt.Time) <= ghsnapshot.StaleThreshold {
			h.tryCIReviewHandoff(ctx, issueID, pr.ID)
		} else {
			h.PRRefresh.Enqueue(pr.InstallationID, pr.RepoOwner, pr.RepoName, pr.PrNumber)
		}
	}
}

func (h *Handler) tryCIReviewHandoff(ctx context.Context, issueID, prID pgtype.UUID) {
	err := h.handoffGreenPR(ctx, issueID, prID)
	_, declined := service.AdmissionReason(err)
	if err != nil && !declined && !errors.Is(err, pgx.ErrNoRows) && !errors.Is(err, service.ErrDuplicatePendingTask) {
		slog.Warn("CI review handoff failed", "issue_id", uuidToString(issueID), "pr_id", uuidToString(prID), "err", err)
	}
}

func (h *Handler) handoffGreenPR(ctx context.Context, issueID, prID pgtype.UUID) error {
	issue, err := h.Queries.GetIssue(ctx, issueID)
	if err != nil || issue.Status != "in_progress" || issue.TriageState.Valid || !issue.ProjectID.Valid ||
		issuestatus.Category(ctx, h.Queries, issue.WorkspaceID, issue.Status) != issuestatus.CategoryStarted {
		return err
	}
	params := db.UpdateIssueParams{
		ID: issue.ID, Status: pgtype.Text{String: ciReviewStep, Valid: true}, ProjectID: issue.ProjectID,
		StartDate: issue.StartDate, DueDate: issue.DueDate, ParentIssueID: issue.ParentIssueID, Stage: issue.Stage,
	}
	hand, err := h.applyIssueWorkflow(ctx, issue, &params, true, false, false, nil)
	if err != nil || hand == nil {
		return nil // A workflow without an eligible review step can still use manual handoffs.
	}
	next := issue
	next.Status, next.AssigneeID, next.AssigneeType = ciReviewStep, params.AssigneeID, params.AssigneeType
	trigger, willRun := h.IssueService.WillEnqueueRun(ctx, service.IssueTriggerInput{
		Issue: next, PrevStatus: issue.Status, AssigneeChanged: true, StatusChanged: true, EnteredHandoffStep: true,
	}, service.IssueTriggerProbe{})
	if !willRun {
		return nil
	}

	pr, err := h.Queries.GetGitHubPullRequestByID(ctx, prID)
	if err != nil || pr.WorkspaceID != issue.WorkspaceID || pr.HeadSha == "" ||
		pr.HeadSha != pr.SnapshotHeadSha || !pr.SnapshotFetchedAt.Valid ||
		time.Since(pr.SnapshotFetchedAt.Time) > ghsnapshot.StaleThreshold ||
		(pr.State != "open" && pr.State != "draft") || pr.ApiMergeable.String != "MERGEABLE" {
		return err
	}
	ws, err := h.Queries.GetWorkspace(ctx, issue.WorkspaceID)
	if err != nil || !githubFeaturesEnabled(ws) {
		return err
	}
	if ready, err := ciReviewAvailable(ctx, h.DB, h.Queries, issue, pr); err != nil || !ready {
		return err
	}
	if ready, err := h.livePRAllowsCIReview(ctx, pr); err != nil || !ready {
		return err
	}

	ctx = withWakeupHandedTo(ctx, uuidToString(trigger.AgentID))
	tx, err := h.beginWakeupWrite(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	q := h.Queries.WithTx(tx)
	// Match the enqueue lock order before excluding every in-flight issue run.
	if _, err := q.LockAgentForTaskEnqueue(ctx, trigger.AgentID); err != nil {
		return err
	}
	if err := q.LockRunAdmission(ctx, db.LockRunAdmissionParams{IssueID: issueID, AgentID: trigger.AgentID}); err != nil {
		return err
	}
	current, err := q.LockIssueByIDForUpdate(ctx, issueID)
	if err != nil || current.Revision != issue.Revision {
		return err
	}
	snapshot, err := q.GetGitHubPRSnapshotForUpdate(ctx, prID)
	if err != nil || snapshot.HeadSha != pr.HeadSha || snapshot.State != pr.State ||
		snapshot.SnapshotFetchedAt != pr.SnapshotFetchedAt || snapshot.ApiMergeable.String != "MERGEABLE" {
		return err
	}
	if ready, err := ciReviewAvailable(ctx, tx, q, current, pr); err != nil || !ready {
		return err
	}

	updated, err := q.UpdateIssue(ctx, params)
	if err != nil {
		return err
	}
	tasks := h.TaskService.ForIssueHandoffTransaction(tx)
	var task db.AgentTaskQueue
	if trigger.AssigneeType == "squad" {
		task, err = tasks.EnqueueTaskForWorkflowSquadLeader(ctx, updated, trigger.AgentID, updated.AssigneeID, ciReviewHandoffNote, service.RunActor{})
	} else {
		task, err = tasks.EnqueueTaskForWorkflowHandoff(ctx, updated, ciReviewHandoffNote, service.RunActor{})
	}
	if err != nil {
		return err
	}
	if err := tx.Commit(ctx); err != nil {
		return err
	}

	resp := issueToResponse(updated, h.getIssuePrefix(ctx, issue.WorkspaceID))
	h.fillStatusCategory(ctx, updated.WorkspaceID, projectaccess.Hidden{}, &resp)
	h.publish(protocol.EventIssueUpdated, uuidToString(issue.WorkspaceID), "system", "", map[string]any{
		"issue": resp, "status_changed": true, "prev_status": issue.Status, "source": "ci_review_handoff",
		"assignee_changed": issue.AssigneeID != updated.AssigneeID || issue.AssigneeType != updated.AssigneeType,
		"prev_assignee_id": uuidToPtr(issue.AssigneeID), "prev_assignee_type": textToPtr(issue.AssigneeType),
		"workflow_handoff": workflowHandoffPayload(updated, hand, h.workflowHandoffBrief(ctx, updated, hand), true),
	})
	h.TaskService.PublishCommittedIssueHandoff(ctx, task)
	return nil
}

// Check receipts and idle state before GitHub reads and repeat under the issue lock.
func ciReviewAvailable(ctx context.Context, conn dbExecutor, q *db.Queries, issue db.Issue, pr db.GithubPullRequest) (bool, error) {
	head, err := q.GetIssueReviewHeadSha(ctx, issue.ID)
	if err != nil || head != pr.HeadSha {
		return false, err
	}
	var idle bool
	err = conn.QueryRow(ctx, `SELECT EXISTS (
		SELECT 1 FROM issue_pull_request l JOIN issue i ON i.id=l.issue_id
		WHERE l.issue_id=$1 AND l.pull_request_id=$2
		AND (i.metadata->>'head_sha' IS DISTINCT FROM $3 OR COALESCE(i.metadata->>'review_verdict','')='')
	) AND NOT EXISTS (
		SELECT 1 FROM agent_task_queue WHERE issue_id=$1 AND (
			status IN ('queued','dispatched','running','waiting_local_directory','deferred')
			OR ((workflow_step=$4 OR handoff_note=$6) AND context->>'head_sha'=$3)
		)
	) AND NOT EXISTS (SELECT 1 FROM agent_review_pass WHERE pull_request_id=$2 AND head_sha=$3)
	AND NOT EXISTS (
		SELECT 1 FROM comment WHERE issue_id=$1 AND question IS NOT NULL
			AND question_answered_at IS NULL AND deleted_at IS NULL
	) AND EXISTS (
		SELECT 1 FROM github_pull_request_check_run WHERE pr_id=$2 AND head_sha=$3
		HAVING bool_or(name<>'no-hold') AND bool_and(status='completed' AND COALESCE(
			conclusion IN ('success','neutral','skipped') OR (name='no-hold' AND conclusion='failure'), false))
	) AND NOT issue_has_open_blockers($5::uuid, $1::uuid)`,
		issue.ID, pr.ID, pr.HeadSha, ciReviewStep, issue.WorkspaceID, ciReviewHandoffNote).Scan(&idle)
	return idle, err
}

func greenCIForReview(checks []ghsnapshot.CheckContext) bool {
	hasCI := false
	for _, check := range checks {
		if check.Status != "completed" {
			return false
		}
		if check.Name == "no-hold" && check.Conclusion == "failure" {
			continue
		}
		switch check.Conclusion {
		case "success", "neutral", "skipped":
			hasCI = hasCI || check.Name != "no-hold"
		default:
			return false
		}
	}
	return hasCI
}

func (h *Handler) livePRAllowsCIReview(ctx context.Context, pr db.GithubPullRequest) (bool, error) {
	client := h.PRRefresh.Client()
	base := fmt.Sprintf("/repos/%s/%s", url.PathEscape(pr.RepoOwner), url.PathEscape(pr.RepoName))
	path := fmt.Sprintf("%s/pulls/%d", base, pr.PrNumber)
	// Native reviews and the workflow's text verdicts both carry a head.
	for _, endpoint := range []string{path + "/reviews", fmt.Sprintf("%s/issues/%d/comments", base, pr.PrNumber)} {
		for page := 1; ; page++ {
			if page > 100 {
				return false, errors.New("review history exceeds pagination limit")
			}
			var entries []struct {
				CommitID string `json:"commit_id"`
				State    string
				Body     string
				User     struct{ Login string }
			}
			if err := client.GetFreshJSON(ctx, pr.InstallationID, fmt.Sprintf("%s?per_page=100&page=%d", endpoint, page), &entries); err != nil || entries == nil {
				return false, err
			}
			for _, entry := range entries {
				firstLine, _, _ := strings.Cut(entry.Body, "\n")
				_, verdict, found := strings.Cut(strings.ReplaceAll(firstLine, "`", ""), " reviewed "+pr.HeadSha+": ")
				trusted := entry.User.Login == "congvc-dev" || entry.User.Login == "re-cheese-dev[bot]"
				if (entry.CommitID == pr.HeadSha && (entry.State == "APPROVED" || entry.State == "CHANGES_REQUESTED")) ||
					(trusted && found && (strings.HasPrefix(verdict, "PASS") || strings.HasPrefix(verdict, "CHANGES NEEDED"))) {
					return false, nil
				}
			}
			if len(entries) < 100 {
				break
			}
		}
	}
	// A rerun on the same head can invalidate stored green CI while we read
	// the review history. Refresh the checks before committing the handoff.
	fresh, err := ghsnapshot.FetchPRSnapshot(ctx, client, pr.InstallationID, pr.RepoOwner, pr.RepoName, pr.PrNumber)
	if err != nil {
		return false, err
	}
	var live struct {
		Head      struct{ SHA string }
		State     string
		Body      string
		Mergeable *bool
		Labels    []struct{ Name string }
	}
	if err := client.GetFreshJSON(ctx, pr.InstallationID, path, &live); err != nil {
		return false, err
	}
	firstLine, _, _ := strings.Cut(live.Body, "\n")
	if fresh.HeadSHA != pr.HeadSha || !greenCIForReview(fresh.Contexts) ||
		live.Head.SHA != pr.HeadSha || live.State != "open" || live.Mergeable == nil || !*live.Mergeable || live.Labels == nil ||
		strings.TrimSpace(firstLine) == "<!-- multica:review-wip -->" || slices.ContainsFunc(live.Labels, func(label struct{ Name string }) bool {
		return strings.EqualFold(label.Name, "hold")
	}) {
		return false, nil
	}
	return true, nil
}
