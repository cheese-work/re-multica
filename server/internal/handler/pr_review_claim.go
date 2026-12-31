package handler

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"regexp"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/multica-ai/multica/server/internal/attribution"
	"github.com/multica-ai/multica/server/internal/integrations/ghsnapshot"
	"github.com/multica-ai/multica/server/internal/issueworkflow"
	obsmetrics "github.com/multica-ai/multica/server/internal/metrics"
	db "github.com/multica-ai/multica/server/pkg/db/generated"
)

const (
	reviewCIWait             = 30 * time.Minute
	reviewClaimLookupTimeout = 2500 * time.Millisecond
)

var opsReviewRequest = regexp.MustCompile(`(?i)\bOpsReview\b`)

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
		_, err := h.TaskService.RequeueTaskForProcessCleanup(ctx, *task)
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
			return h.checkGitHubReviewClaim(ctx, issue, pr, task)
		}
	}
	return nil
}

func (h *Handler) isWorkflowReviewer(ctx context.Context, issue db.Issue, task db.AgentTaskQueue) (bool, error) {
	def, project, err := issueworkflow.ForProject(ctx, h.Queries, issue.WorkspaceID, issue.ProjectID)
	if err != nil || def == nil {
		return false, err
	}
	step, ok := def.Step(ciReviewStep)
	if !ok {
		return false, nil
	}
	kind, id, _ := issueworkflow.ResolveHandler(step, project, issue.CreatorType, issue.CreatorID)
	if kind == "squad" {
		squad, err := h.Queries.GetSquadInWorkspace(ctx, db.GetSquadInWorkspaceParams{ID: id, WorkspaceID: issue.WorkspaceID})
		return err == nil && squad.LeaderID == task.AgentID, err
	}
	return kind == "agent" && id == task.AgentID, nil
}

func (h *Handler) checkGitHubReviewClaim(ctx context.Context, issue db.Issue, pr db.ListPullRequestsByIssueRow, task *db.AgentTaskQueue) *claimBuildFailure {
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
		// Attribution carries the actor of the accepted action, including edits.
		memberRequest := task.TriggerEvidenceKind.String == string(attribution.EvidenceComment) &&
			task.OriginatorSource.String == string(attribution.SourceDirectHuman)
		explicit = memberRequest || (!task.TriggerEvidenceKind.Valid && comment.AuthorType == "member") ||
			(opsReviewRequest.MatchString(comment.Content) &&
				strings.Contains(comment.Content, "mention://agent/"+uuidToString(task.AgentID)+")"))
	}
	if explicit {
		red := h.storedReviewWasRed(ctx, pr)
		_, err := h.DB.Exec(ctx, `UPDATE agent_task_queue SET context=COALESCE(context,'{}'::jsonb) ||
			jsonb_build_object('head_sha',$3::text,'review_ci_admitted',$3::text,'review_ci_started_red',$4::bool)
			WHERE id=$1 AND dispatched_at=$2 AND status IN ('dispatched','waiting_local_directory')`, task.ID, task.DispatchedAt, pr.HeadSha, red)
		if err != nil {
			slog.Warn("record review override", "task_id", uuidToString(task.ID), "error", err)
		}
		return nil
	}

	started := time.Now()
	ready, err := h.lookupClaimReviewCI(ctx, pr)
	unavailable := err != nil && !errors.Is(err, ghsnapshot.ErrHeadChanged)
	if unavailable {
		slog.Warn("review CI unavailable", "pr_id", uuidToString(pr.ID), "lookup_elapsed", time.Since(started), "error", err)
	}
	if !errors.Is(err, ghsnapshot.ErrHeadChanged) && !ready && !input.Notified && time.Since(task.CreatedAt.Time) >= reviewCIWait {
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
	delay := time.Minute
	if input.Notified {
		delay = 10 * time.Minute
	}
	requeued, err := h.delayClaimRetry(ctx, task, delay, unavailable, map[string]any{
		"review_ci_delayed": true, "review_ci_timeout_notified": input.Notified, "review_ci_unavailable": unavailable,
	})
	if err != nil {
		return h.rejectClaimSourceLoad(ctx, task, err, "review delay", uuidToString(issue.ID))
	}
	if requeued && !input.Delayed {
		obsmetrics.ReviewCI.WithLabelValues("delayed").Inc()
	}
	return &claimBuildFailure{outcome: "review_ci_wait", settled: true}
}

func (h *Handler) lookupClaimReviewCI(ctx context.Context, pr db.ListPullRequestsByIssueRow) (bool, error) {
	budget := reviewClaimLookupTimeout
	if deadline, ok := ctx.Deadline(); ok {
		remaining := time.Until(deadline)
		// Leave time to settle this claim and continue building the batch.
		budget = min(budget, remaining-min(time.Second, remaining/2))
	}
	lookupCtx, cancel := context.WithTimeout(ctx, budget)
	defer cancel()
	type result struct {
		ready bool
		err   error
	}
	done := make(chan result, 1)
	refresh := h.PRRefresh
	// The GitHub client can join a token refresh started by another caller.
	// Keep the claim deadline even while that shared refresh finishes.
	go func() {
		_, ready, err := fetchLiveReviewCI(lookupCtx, refresh, pr.InstallationID, pr.RepoOwner, pr.RepoName, pr.PrNumber, pr.HeadSha)
		done <- result{ready: ready, err: err}
	}()
	select {
	case res := <-done:
		if res.err == nil && lookupCtx.Err() != nil {
			return false, lookupCtx.Err()
		}
		return res.ready, res.err
	case <-lookupCtx.Done():
		return false, lookupCtx.Err()
	}
}

func (h *Handler) reserveReviewHead(ctx context.Context, pr db.ListPullRequestsByIssueRow, task *db.AgentTaskQueue) (bool, bool, error) {
	tx, err := h.beginWakeupWrite(ctx)
	if err != nil {
		return false, false, err
	}
	defer tx.Rollback(ctx)
	if _, err := tx.Exec(ctx, "SELECT pg_advisory_xact_lock(hashtextextended('review-ci:' || $1::text, 0))", task.IssueID); err != nil {
		return false, false, err
	}
	// A hand-back's issue revision or a new comment identifies a separate request
	// on the same code. Automatic CI handoffs and reruns still deduplicate by head.
	var request struct {
		Revision *int64 `json:"workflow_handoff_revision"`
	}
	if task.HandoffNote.String != ciReviewHandoffNote {
		_ = json.Unmarshal(task.Context, &request)
	}
	commentID := task.TriggerCommentID
	if task.RerunOfTaskID.Valid || request.Revision != nil {
		commentID = pgtype.UUID{}
	}
	var otherStarted, otherClaimed bool
	if err := tx.QueryRow(ctx, `SELECT COALESCE(bool_or(status IN ('running','completed') AND started_at IS NOT NULL AND
		(workflow_step='agent_review' OR context->>'review_ci_admitted'=$4)
		AND ($5::bigint IS NULL OR context->'workflow_handoff_revision'=to_jsonb($5::bigint))
		AND ($6::uuid IS NULL OR trigger_comment_id=$6 OR $6=ANY(delivered_comment_ids))), false),
		COALESCE(bool_or(status IN ('dispatched','waiting_local_directory') AND context->>'review_ci_admitted'=$4), false)
		FROM agent_task_queue WHERE issue_id=$1 AND agent_id=$2 AND id<>$3 AND context->>'head_sha'=$4`,
		task.IssueID, task.AgentID, task.ID, pr.HeadSha, request.Revision, commentID).Scan(&otherStarted, &otherClaimed); err != nil {
		return false, false, err
	}
	// A wakeup carries no revision or comment, but it is still a new request.
	if otherStarted && !task.RetryOfTaskID.Valid && task.TriggerEvidenceKind.String != "issue_wakeup" {
		return false, true, nil
	}
	if otherClaimed {
		return false, false, nil
	}
	err = tx.QueryRow(ctx, `UPDATE agent_task_queue
		SET context=COALESCE(context,'{}'::jsonb) || jsonb_build_object('head_sha',$4::text,'review_ci_admitted',$4::text)
		WHERE id=$1 AND runtime_id=$2 AND dispatched_at=$3 AND status IN ('dispatched','waiting_local_directory') AND started_at IS NULL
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

func (h *Handler) returnReviewCIToAuthor(ctx context.Context, issue db.Issue, pr db.ListPullRequestsByIssueRow, review db.AgentTaskQueue) bool {
	if issue.AssigneeType.String != "agent" || !issue.AssigneeID.Valid || issue.AssigneeID == review.AgentID {
		if err := h.DB.QueryRow(ctx, `SELECT agent_id FROM agent_task_queue
			WHERE issue_id=$1 AND workflow_step='in_progress' AND started_at IS NOT NULL AND agent_id<>$2
			ORDER BY started_at DESC LIMIT 1`, issue.ID, review.AgentID).Scan(&issue.AssigneeID); err != nil {
			return false
		}
	}
	_, err := h.TaskService.EnqueueTaskForIssueWithHandoff(ctx, issue, reviewCITimeoutNote(pr.PrNumber, pr.HeadSha), review.OriginatorUserID)
	return err == nil
}

func reviewCITimeoutNote(number int32, head string) string {
	return fmt.Sprintf("Review is waiting for green CI. Pull request #%d, commit %s. Check GitHub access, required checks, and merge conflicts so review can resume.", number, head)
}
