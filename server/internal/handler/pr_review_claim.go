package handler

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/multica-ai/multica/server/internal/attribution"
	"github.com/multica-ai/multica/server/internal/integrations/ghsnapshot"
	"github.com/multica-ai/multica/server/internal/issueworkflow"
	obsmetrics "github.com/multica-ai/multica/server/internal/metrics"
	"github.com/multica-ai/multica/server/internal/service"
	db "github.com/multica-ai/multica/server/pkg/db/generated"
)

const (
	reviewCIWait             = 30 * time.Minute
	reviewClaimLookupTimeout = 20 * time.Second
	reviewClaimLookupRetry   = 5 * time.Second
	reviewClaimResultTTL     = 30 * time.Second
	// A green result must outlive the daemon's three-minute WebSocket safety
	// poll, or a missed wakeup could leave it expired at every claim.
	reviewClaimReadyTTL    = 5 * time.Minute
	reviewClaimLookupLimit = 32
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
		_, err := h.TaskService.RequeueUnstartedClaim(ctx, *task, "review head changed")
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
			return h.checkGitHubReviewClaim(ctx, issue, pr, task, expectedHead != "")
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

func (h *Handler) checkGitHubReviewClaim(ctx context.Context, issue db.Issue, pr db.ListPullRequestsByIssueRow, task *db.AgentTaskQueue, starting bool) *claimBuildFailure {
	var input struct {
		Unavailable   bool   `json:"review_ci_unavailable"`
		ConflictHead  string `json:"review_ci_conflict_head"`
		Delayed       bool   `json:"review_ci_delayed"`
		Notified      bool   `json:"review_ci_timeout_notified"`
		LoggedRedHead string `json:"review_ci_logged_red_head"`
		CheckedPR     string `json:"review_ci_checked_pr"`
		PRVersion     int64  `json:"review_ci_pr_version"`
		ValidUntil    int64  `json:"review_ci_valid_until"`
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
		_, err := h.DB.Exec(ctx, `UPDATE agent_task_queue SET context=COALESCE(context,'{}'::jsonb)-'review_ci_conflict_head' ||
			jsonb_build_object('head_sha',$3::text,'review_ci_admitted',$3::text,'review_ci_started_red',$4::bool)
			WHERE id=$1 AND dispatched_at=$2 AND status IN ('dispatched','waiting_local_directory')`, task.ID, task.DispatchedAt, pr.HeadSha, red)
		if err != nil {
			// The start confirms a marked review again. Without the mark, a run
			// with no comment would start on the evidence of this claim alone.
			return h.rejectClaimSourceLoad(ctx, task, err, "review admission", uuidToString(issue.ID))
		}
		return nil
	}

	var result reviewClaimResult
	var pending bool
	validUntil := time.UnixMicro(input.ValidUntil)
	if starting && input.CheckedPR == uuidToString(pr.ID) &&
		input.PRVersion == pr.UpdatedAt.Time.UnixMicro() && time.Now().Before(validUntil) {
		// Start may be routed to a different backend replica than claim.
		result = reviewClaimResult{ready: true}
	} else if starting {
		// Preparation outlived the grant. StartTask is outside the batch claim
		// budget, so check again here rather than requeue and prepare forever.
		lookupCtx, cancel := context.WithTimeout(ctx, reviewClaimLookupTimeout)
		result = fetchReviewClaimResult(lookupCtx, h.PRRefresh, pr)
		cancel()
	} else {
		result, pending = h.lookupClaimReviewCI(pr)
	}
	ready, err := result.ready, result.err
	unavailable := err != nil && !errors.Is(err, ghsnapshot.ErrHeadChanged)
	if !pending && !errors.Is(err, ghsnapshot.ErrHeadChanged) && !ready && !input.Notified {
		earlyHandback := result.requiredCIFailed && result.earlyHandbackAllowed && os.Getenv("MULTICA_FLOW_RECOVERY") == "enabled"
		stopped := false
		if earlyHandback {
			var handbackErr error
			input.Notified, handbackErr = h.returnRedReviewToAuthor(ctx, issue, pr, *task)
			stopped = errors.Is(handbackErr, errRecoveryStopped)
			if handbackErr != nil && !stopped {
				return h.rejectClaimSourceLoad(ctx, task, handbackErr, "red CI hand-back", uuidToString(issue.ID))
			}
		}
		if !stopped && !input.Notified && time.Since(task.CreatedAt.Time) >= reviewCIWait {
			input.Notified = h.returnReviewCIToAuthor(ctx, issue, pr, *task)
		}
	}
	if ready {
		admitted, covered, claimErr := h.reserveReviewHead(ctx, pr, task, time.Now().Add(reviewClaimResultTTL))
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
	if pending {
		delay = reviewClaimLookupRetry
	} else if input.Notified {
		delay = 10 * time.Minute
	}
	// An in-flight lookup has no availability result yet.
	lastUnavailable := unavailable || (pending && input.Unavailable)
	conflictHead := ""
	if result.conflict || (pending && input.ConflictHead == pr.HeadSha) {
		conflictHead = pr.HeadSha
	}
	fields := map[string]any{
		"review_ci_delayed": true, "review_ci_timeout_notified": input.Notified, "review_ci_unavailable": lastUnavailable,
		"review_ci_conflict_head": conflictHead,
	}
	if unavailable {
		fields["claim_source_error"] = fmt.Sprintf("load review CI: %v", err)
	}
	logRed := result.requiredCIFailed && input.LoggedRedHead != pr.HeadSha
	if logRed {
		fields["review_ci_logged_red_head"] = pr.HeadSha
	}
	// Healthy CI waits release the claim without incrementing diagnostic counters.
	mode := claimRetryClearFailure
	requeueReason := ""
	if unavailable {
		mode = claimRetryBackoff
		requeueReason = "review CI lookup unavailable"
	} else if pending {
		mode = claimRetryKeepFailure
	}
	requeued, err := h.delayClaimRetry(ctx, task, delay, mode, requeueReason, fields)
	if err != nil {
		return h.deferClaimSourceLoad(ctx, task, err, "review delay", uuidToString(issue.ID), false)
	}
	if requeued && logRed {
		slog.Info("review CI hand-back candidate", "issue_id", uuidToString(issue.ID),
			"task_id", uuidToString(task.ID), "pr_id", uuidToString(pr.ID), "head_sha", pr.HeadSha)
	}
	if requeued && pending {
		h.wakeWhenReviewCIKnown(reviewClaimLookupKey{prID: pr.ID, head: pr.HeadSha}, task.ID)
	}
	if requeued && !input.Delayed {
		obsmetrics.ReviewCI.WithLabelValues("delayed").Inc()
	}
	return &claimBuildFailure{outcome: "review_ci_wait", settled: true}
}

// clearOldReviewConflicts stops waiting reviews from naming a conflict that was
// found on a commit no linked pull request points at any more. It changes only
// the shown reason, not when the review is claimed. A claimed review counts too:
// it keeps its stored conflict when it returns to the queue.
func (h *Handler) clearOldReviewConflicts(ctx context.Context, prID pgtype.UUID) {
	// The new head is committed, so this must finish after the request is gone.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	rows, err := h.DB.Query(ctx, `UPDATE agent_task_queue t SET context=t.context-'review_ci_conflict_head'
		WHERE t.status IN ('queued','dispatched','waiting_local_directory','deferred') AND t.context->>'review_ci_conflict_head'<>''
		  AND t.issue_id IN (SELECT issue_id FROM issue_pull_request WHERE pull_request_id=$1)
		  AND NOT EXISTS (SELECT 1 FROM issue_pull_request ip JOIN github_pull_request pr ON pr.id=ip.pull_request_id
			WHERE ip.issue_id=t.issue_id AND pr.head_sha=t.context->>'review_ci_conflict_head')
		RETURNING t.id`, prID)
	var ids []pgtype.UUID
	if err == nil {
		ids, err = pgx.CollectRows(rows, pgx.RowTo[pgtype.UUID])
	}
	if err != nil {
		slog.Warn("clear old review conflict", "pr_id", uuidToString(prID), "error", err)
		return
	}
	for _, id := range ids {
		if task, err := h.Queries.GetAgentTask(ctx, id); err == nil && task.Status == "queued" {
			h.TaskService.BroadcastTaskQueued(ctx, task)
		}
	}
}

type reviewClaimLookupKey struct {
	prID pgtype.UUID
	head string
}

type reviewClaimResult struct {
	prUpdatedAt          time.Time
	expiresAt            time.Time
	ready                bool
	requiredCIFailed     bool
	conflict             bool // only explains the wait; ready already covers it
	earlyHandbackAllowed bool
	err                  error
}

type reviewClaimLookups struct {
	mu      sync.Mutex
	results map[reviewClaimLookupKey]reviewClaimResult
	waiters map[reviewClaimLookupKey]map[pgtype.UUID]bool
	active  int
}

// A changed PR snapshot invalidates the last live result for this head so an
// observed CI change cannot reuse a previous green result.
func (h *Handler) lookupClaimReviewCI(pr db.ListPullRequestsByIssueRow) (reviewClaimResult, bool) {
	lookups := h.reviewClaimLookups
	if lookups == nil {
		return reviewClaimResult{err: errors.New("review CI lookup is not configured")}, false
	}
	lookups.mu.Lock()
	defer lookups.mu.Unlock()

	now := time.Now()
	for key, result := range lookups.results {
		if !result.expiresAt.IsZero() && !now.Before(result.expiresAt) {
			delete(lookups.results, key)
		}
	}
	key := reviewClaimLookupKey{prID: pr.ID, head: pr.HeadSha}
	if result, ok := lookups.results[key]; ok {
		if result.expiresAt.IsZero() {
			return reviewClaimResult{}, true
		}
		if result.prUpdatedAt.Equal(pr.UpdatedAt.Time) {
			return result, false
		}
	}
	if lookups.active >= reviewClaimLookupLimit {
		return reviewClaimResult{}, true
	}
	if lookups.results == nil {
		lookups.results = make(map[reviewClaimLookupKey]reviewClaimResult)
	}
	lookups.results[key] = reviewClaimResult{}
	lookups.active++
	refresh := h.PRRefresh
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), reviewClaimLookupTimeout)
		defer cancel()
		result := fetchReviewClaimResult(ctx, refresh, pr)
		lookups.mu.Lock()
		lookups.active--
		lookups.results[key] = result
		waiters := lookups.waiters[key]
		delete(lookups.waiters, key)
		lookups.mu.Unlock()
		for taskID := range waiters {
			h.wakeReviewClaim(taskID)
		}
	}()
	return reviewClaimResult{}, true
}

func fetchReviewClaimResult(ctx context.Context, refresh *ghsnapshot.Manager, pr db.ListPullRequestsByIssueRow) reviewClaimResult {
	started := time.Now()
	live, ready, requiredCIFailed, err := fetchLiveReviewCI(ctx, refresh, pr.InstallationID, pr.RepoOwner, pr.RepoName, pr.PrNumber, pr.HeadSha)
	elapsed := time.Since(started)
	if err == nil && ctx.Err() != nil {
		ready, requiredCIFailed, err = false, false, ctx.Err()
	}
	if err != nil && !errors.Is(err, ghsnapshot.ErrHeadChanged) {
		slog.Warn("review CI unavailable", "pr_id", uuidToString(pr.ID), "lookup_elapsed", elapsed, "error", err)
	} else {
		slog.Debug("review CI lookup finished", "pr_id", uuidToString(pr.ID), "lookup_elapsed", elapsed, "ready", ready)
	}
	ttl := reviewClaimResultTTL
	if ready {
		ttl = reviewClaimReadyTTL
	}
	allowed := live != nil && live.Labels != nil && !slices.ContainsFunc(live.Labels, func(label struct{ Name string }) bool {
		return strings.EqualFold(label.Name, "hold")
	})
	conflict := err == nil && live != nil && live.HeadSHA == pr.HeadSha && live.Mergeable == "CONFLICTING"
	return reviewClaimResult{prUpdatedAt: pr.UpdatedAt.Time, expiresAt: time.Now().Add(ttl),
		ready: ready, requiredCIFailed: requiredCIFailed, conflict: conflict, earlyHandbackAllowed: allowed, err: err}
}

// Register only after the requeue committed, so a fast lookup cannot wake the
// task before its delay is written.
func (h *Handler) wakeWhenReviewCIKnown(key reviewClaimLookupKey, taskID pgtype.UUID) {
	lookups := h.reviewClaimLookups
	lookups.mu.Lock()
	result, ok := lookups.results[key]
	if ok && result.expiresAt.IsZero() {
		if lookups.waiters == nil {
			lookups.waiters = make(map[reviewClaimLookupKey]map[pgtype.UUID]bool)
		}
		if lookups.waiters[key] == nil {
			lookups.waiters[key] = make(map[pgtype.UUID]bool)
		}
		lookups.waiters[key][taskID] = true
	}
	lookups.mu.Unlock()
	// Without a result or a running lookup (limit reached), the delay retries.
	if ok && !result.expiresAt.IsZero() {
		h.wakeReviewClaim(taskID)
	}
}

// An idle daemon sleeps through a short not_before, so make the task due and
// tell its runtime once the lookup has an answer.
func (h *Handler) wakeReviewClaim(taskID pgtype.UUID) {
	ctx, cancel := context.WithTimeout(context.Background(), batchClaimRecoveryTimeout)
	defer cancel()
	var runtimeID pgtype.UUID
	err := h.DB.QueryRow(ctx, `UPDATE agent_task_queue SET not_before=now()
		WHERE id=$1 AND status='queued' AND context->>'review_ci_delayed'='true'
		RETURNING runtime_id`, taskID).Scan(&runtimeID)
	if errors.Is(err, pgx.ErrNoRows) {
		return
	}
	if err != nil {
		slog.Warn("wake review claim", "task_id", uuidToString(taskID), "error", err)
		return
	}
	h.TaskService.NotifyRuntimeMayHaveWork(runtimeID)
}

func (h *Handler) reserveReviewHead(ctx context.Context, pr db.ListPullRequestsByIssueRow, task *db.AgentTaskQueue, expiresAt time.Time) (bool, bool, error) {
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
	// A retry copies this context, so the conflict of an earlier wait ends here.
	err = tx.QueryRow(ctx, `UPDATE agent_task_queue
		SET context=COALESCE(context,'{}'::jsonb)-'review_ci_conflict_head' || jsonb_build_object(
			'head_sha',$4::text,'review_ci_admitted',$4::text,'review_ci_checked_pr',$5::uuid,
			'review_ci_pr_version',$7::bigint,'review_ci_valid_until',$8::bigint)
		WHERE id=$1 AND runtime_id=$2 AND dispatched_at=$3 AND status IN ('dispatched','waiting_local_directory') AND started_at IS NULL
		AND EXTRACT(EPOCH FROM clock_timestamp()) * 1000000 < $8::bigint
		AND EXISTS (SELECT 1 FROM github_pull_request WHERE id=$5 AND head_sha=$4 AND updated_at=$6 AND state IN ('open','draft'))
		RETURNING context`, task.ID, task.RuntimeID, task.DispatchedAt, pr.HeadSha, pr.ID,
		pr.UpdatedAt, pr.UpdatedAt.Time.UnixMicro(), expiresAt.UnixMicro()).Scan(&task.Context)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, false, nil
	}
	if err != nil {
		return false, false, err
	}
	return true, false, tx.Commit(ctx)
}

func (h *Handler) returnReviewCIToAuthor(ctx context.Context, issue db.Issue, pr db.ListPullRequestsByIssueRow, review db.AgentTaskQueue) bool {
	return h.returnReviewToAuthor(ctx, issue, reviewCITimeoutNote(pr.PrNumber, pr.HeadSha), review) == nil
}

// errNoReviewAuthor means no agent can take the hand-back, so a retry is useless.
var errNoReviewAuthor = errors.New("review has no agent author")

func (h *Handler) returnReviewToAuthor(ctx context.Context, issue db.Issue, note string, review db.AgentTaskQueue) error {
	if issue.AssigneeType.String != "agent" || !issue.AssigneeID.Valid || issue.AssigneeID == review.AgentID {
		if err := h.DB.QueryRow(ctx, `SELECT agent_id FROM agent_task_queue
			WHERE issue_id=$1 AND workflow_step='in_progress' AND started_at IS NOT NULL AND agent_id<>$2
			ORDER BY started_at DESC LIMIT 1`, issue.ID, review.AgentID).Scan(&issue.AssigneeID); errors.Is(err, pgx.ErrNoRows) {
			return errNoReviewAuthor
		} else if err != nil {
			return err
		}
	}
	tx, err := h.beginWakeupWrite(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	q := h.Queries.WithTx(tx)
	if _, err := q.LockAgentForTaskEnqueue(ctx, issue.AssigneeID); err != nil {
		return err
	}
	if err := q.LockRunAdmission(ctx, db.LockRunAdmissionParams{IssueID: issue.ID, AgentID: issue.AssigneeID}); err != nil {
		return err
	}
	allowed, err := service.RecoveryAllowed(ctx, tx, issue.ID, issue.AssigneeID)
	if err != nil {
		return err
	}
	if !allowed {
		return errRecoveryStopped
	}
	issue.AssigneeType = pgtype.Text{String: "agent", Valid: true}
	task, err := h.TaskService.ForIssueHandoffTransaction(tx).EnqueueTaskForIssueWithHandoff(ctx, issue, note, service.RunActor{UserID: review.OriginatorUserID, AttributionOnly: true})
	if errors.Is(err, service.ErrAgentArchived) {
		return errNoReviewAuthor
	}
	if err != nil {
		return err
	}
	if err := tx.Commit(ctx); err != nil {
		return err
	}
	h.TaskService.PublishCommittedIssueHandoff(ctx, task)
	return nil
}

func reviewCITimeoutNote(number int32, head string) string {
	return fmt.Sprintf("Review is waiting for green CI. Pull request #%d, commit %s. Check GitHub access, required checks, and merge conflicts so review can resume.", number, head)
}
