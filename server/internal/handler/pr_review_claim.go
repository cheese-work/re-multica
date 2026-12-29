package handler

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/multica-ai/multica/server/internal/issueworkflow"
	obsmetrics "github.com/multica-ai/multica/server/internal/metrics"
	"github.com/multica-ai/multica/server/internal/service"
	db "github.com/multica-ai/multica/server/pkg/db/generated"
)

const reviewCIWait = 30 * time.Minute

func (h *Handler) checkPRReviewClaim(ctx context.Context, issue db.Issue, task *db.AgentTaskQueue, expectedHead string) *claimBuildFailure {
	reviewer, err := h.isWorkflowReviewer(ctx, issue, *task)
	if err != nil {
		return h.rejectClaimSourceLoad(ctx, task, err, "review workflow", uuidToString(issue.ID))
	}
	if !reviewer {
		return nil
	}
	head, err := h.Queries.GetIssueReviewHeadSha(ctx, issue.ID)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return h.rejectClaimSourceLoad(ctx, task, err, "review head", uuidToString(issue.ID))
	}
	if expectedHead != "" && head != expectedHead {
		_, err := h.TaskService.RequeueTaskAfterClaimFailure(ctx, *task)
		if err != nil {
			return h.rejectClaimSourceLoad(ctx, task, err, "review head changed", uuidToString(issue.ID))
		}
		return &claimBuildFailure{outcome: "review_head_changed", settled: true}
	}
	if head == "" {
		return nil
	}
	prs, err := h.Queries.ListPullRequestsByIssue(ctx, issue.ID)
	if err != nil {
		return h.rejectClaimSourceLoad(ctx, task, err, "review pull request", uuidToString(issue.ID))
	}
	for _, pr := range prs {
		if pr.HeadSha == head && (pr.State == "open" || pr.State == "draft") {
			row, err := h.Queries.GetGitHubPullRequestByID(ctx, pr.ID)
			if err != nil {
				return h.rejectClaimSourceLoad(ctx, task, err, "review pull request", uuidToString(pr.ID))
			}
			return h.checkGitHubReviewClaim(ctx, issue, row, task)
		}
	}
	return nil
}

func (h *Handler) isWorkflowReviewer(ctx context.Context, issue db.Issue, task db.AgentTaskQueue) (bool, error) {
	if !issue.ProjectID.Valid {
		return false, nil
	}
	def, project, err := issueworkflow.ForProject(ctx, h.Queries, issue.WorkspaceID, issue.ProjectID)
	if err != nil || def == nil {
		return false, err
	}
	step, ok := def.Step(ciReviewStep)
	if !ok {
		return false, nil
	}
	kind, id, ok := issueworkflow.ResolveHandler(step, project, issue.CreatorType, issue.CreatorID)
	if !ok {
		return false, nil
	}
	if kind == "squad" {
		squad, err := h.Queries.GetSquadInWorkspace(ctx, db.GetSquadInWorkspaceParams{ID: id, WorkspaceID: issue.WorkspaceID})
		return err == nil && squad.LeaderID == task.AgentID, err
	}
	return kind == "agent" && id == task.AgentID, nil
}

func (h *Handler) checkGitHubReviewClaim(ctx context.Context, issue db.Issue, pr db.GithubPullRequest, task *db.AgentTaskQueue) *claimBuildFailure {
	var input struct {
		Delayed  bool `json:"review_ci_delayed"`
		Notified bool `json:"review_ci_timeout_notified"`
	}
	_ = json.Unmarshal(task.Context, &input)
	explicit := task.TriggerEvidenceKind.String == "rerun"
	if task.TriggerEvidenceKind.String == "issue_wakeup" {
		err := h.DB.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM issue_wakeup_receipt WHERE task_id=$1
			AND event_type='wakeup.manual' AND NOT payload ? 'requested_by_agent')`, task.ID).Scan(&explicit)
		if err != nil {
			return h.rejectClaimSourceLoad(ctx, task, err, "review wakeup receipt", uuidToString(issue.ID))
		}
	}
	if !explicit && task.TriggerCommentID.Valid && !task.ForceFreshSession {
		comment, err := h.Queries.GetCommentInWorkspace(ctx, db.GetCommentInWorkspaceParams{ID: task.TriggerCommentID, WorkspaceID: issue.WorkspaceID})
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return h.rejectClaimSourceLoad(ctx, task, err, "review request", uuidToString(issue.ID))
		}
		first, _, _ := strings.Cut(strings.TrimSpace(comment.Content), "\n")
		explicit = strings.Contains(comment.Content, "mention://agent/"+uuidToString(task.AgentID)+")") &&
			(comment.AuthorType == "member" || strings.HasPrefix(first, "OpsReview "))
	}
	if explicit {
		red := pr.SnapshotHeadSha == pr.HeadSha && pr.ChecksRollupState.String == "FAILURE"
		_, err := h.DB.Exec(ctx, `UPDATE agent_task_queue SET context=COALESCE(context,'{}'::jsonb) ||
			jsonb_build_object('head_sha',$3::text,'review_ci_admitted',$3::text,'review_ci_started_red',$4::bool)
			WHERE id=$1 AND dispatched_at=$2 AND status='dispatched'`, task.ID, task.DispatchedAt, pr.HeadSha, red)
		if err != nil {
			slog.Warn("record review override", "task_id", uuidToString(task.ID), "error", err)
		}
		return nil
	}

	_, ready, err := h.liveReviewCI(ctx, pr)
	if err != nil {
		slog.Warn("review CI unavailable", "pr_id", uuidToString(pr.ID), "error", err)
	}
	if !ready && !input.Notified && time.Since(task.CreatedAt.Time) >= reviewCIWait {
		input.Notified = h.returnReviewCIToAuthor(ctx, issue, pr, *task)
	}
	if ready {
		admitted, covered, claimErr := h.reserveReviewHead(ctx, pr, task)
		if claimErr != nil {
			return h.rejectClaimSourceLoad(ctx, task, claimErr, "review reservation", uuidToString(issue.ID))
		}
		if covered {
			return h.cancelClaimedTaskBeforeLaunch(ctx, task, "", "review_already_started", "Review already started on this head.")
		}
		if admitted {
			return nil
		}
		// Another claim may still be preparing. Retry until that claim starts
		// or releases its reservation.
	}
	result, err := h.DB.Exec(ctx, `WITH binding AS MATERIALIZED (SELECT id,runtime_id FROM agent WHERE id=$5 FOR KEY SHARE)
		UPDATE agent_task_queue SET status='queued', not_before=now()+interval '1 minute',
		runtime_id=COALESCE(pilot_runtime_id,binding.runtime_id,agent_task_queue.runtime_id),
		dispatched_at=NULL, first_dispatched_at=NULL, prepare_lease_expires_at=NULL, delivered_comment_ids='{}',
		context=COALESCE(context,'{}'::jsonb) || jsonb_build_object('review_ci_delayed',true,'review_ci_timeout_notified',$4::bool)
		FROM binding WHERE agent_task_queue.id=$1 AND agent_task_queue.runtime_id=$2 AND dispatched_at=$3
		AND status='dispatched' AND started_at IS NULL`,
		task.ID, task.RuntimeID, task.DispatchedAt, input.Notified, task.AgentID)
	if err != nil {
		return h.rejectClaimSourceLoad(ctx, task, err, "review delay", uuidToString(issue.ID))
	}
	if result.RowsAffected() != 0 && !input.Delayed {
		obsmetrics.ReviewCI.WithLabelValues("delayed").Inc()
	}
	return &claimBuildFailure{outcome: "review_ci_wait", settled: true}
}

func (h *Handler) reserveReviewHead(ctx context.Context, pr db.GithubPullRequest, task *db.AgentTaskQueue) (bool, bool, error) {
	tx, err := h.beginWakeupWrite(ctx)
	if err != nil {
		return false, false, err
	}
	defer tx.Rollback(ctx)
	if _, err := tx.Exec(ctx, "SELECT pg_advisory_xact_lock(hashtextextended('review-ci:' || $1::text, 0))", task.IssueID); err != nil {
		return false, false, err
	}
	var otherStarted, otherClaimed bool
	if err := tx.QueryRow(ctx, `SELECT COALESCE(bool_or(started_at IS NOT NULL AND (workflow_step='agent_review' OR context->>'review_ci_admitted'=$4 OR trigger_evidence_kind='rerun')), false),
		COALESCE(bool_or(status IN ('dispatched','waiting_local_directory') AND context->>'review_ci_admitted'=$4), false)
		FROM agent_task_queue WHERE issue_id=$1 AND agent_id=$2 AND id<>$3 AND context->>'head_sha'=$4`,
		task.IssueID, task.AgentID, task.ID, pr.HeadSha).Scan(&otherStarted, &otherClaimed); err != nil {
		return false, false, err
	}
	if otherStarted {
		return false, true, nil
	}
	if otherClaimed {
		return false, false, nil
	}
	err = tx.QueryRow(ctx, `UPDATE agent_task_queue
		SET context=COALESCE(context,'{}'::jsonb) || jsonb_build_object('head_sha',$4::text,'review_ci_admitted',$4::text)
		WHERE id=$1 AND runtime_id=$2 AND dispatched_at=$3 AND status='dispatched' AND started_at IS NULL
		AND EXISTS (SELECT 1 FROM github_pull_request WHERE id=$5 AND head_sha=$4 AND state IN ('open','draft'))
		RETURNING context`, task.ID, task.RuntimeID, task.DispatchedAt, pr.HeadSha, pr.ID).Scan(&task.Context)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, false, nil
	}
	if err != nil {
		return false, false, err
	}
	return true, false, tx.Commit(ctx)
}

func (h *Handler) returnReviewCIToAuthor(ctx context.Context, issue db.Issue, pr db.GithubPullRequest, review db.AgentTaskQueue) bool {
	worker := issue.AssigneeID
	if issue.AssigneeType.String != "agent" || worker == review.AgentID {
		if err := h.DB.QueryRow(ctx, `SELECT agent_id FROM agent_task_queue
			WHERE issue_id=$1 AND workflow_step='in_progress' AND started_at IS NOT NULL AND agent_id<>$2
			ORDER BY started_at DESC LIMIT 1`, issue.ID, review.AgentID).Scan(&worker); err != nil {
			return false
		}
	}
	if !worker.Valid {
		return false
	}
	issue.AssigneeID = worker
	note := fmt.Sprintf("Review is waiting for green CI and a conflict-free head. Pull request #%d, commit %s. Inspect required checks and fix missing or failing checks or conflicts, then let review resume.", pr.PrNumber, pr.HeadSha)
	_, err := h.TaskService.EnqueueTaskForIssueWithHandoff(ctx, issue, note, review.OriginatorUserID)
	return err == nil || errors.Is(err, service.ErrDuplicatePendingTask)
}
