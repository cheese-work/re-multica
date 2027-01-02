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
	obsmetrics "github.com/multica-ai/multica/server/internal/metrics"
	"github.com/multica-ai/multica/server/internal/projectaccess"
	"github.com/multica-ai/multica/server/internal/service"
	db "github.com/multica-ai/multica/server/pkg/db/generated"
	"github.com/multica-ai/multica/server/pkg/protocol"
)

const (
	ciReviewStep        = "agent_review"
	ciReviewHandoffNote = "CI finished green on the current pull request head."
)

var errReviewCIWaiting = errors.New("review CI waiting")

func (h *Handler) reviewIssuesForCISnapshot(ctx context.Context, prID pgtype.UUID, unavailable bool) {
	ids, err := h.Queries.ListIssueIDsForPullRequest(ctx, prID)
	if err != nil {
		return
	}
	if !unavailable {
		pr, err := h.Queries.GetGitHubPullRequestByID(ctx, prID)
		if err == nil && pr.State == "draft" && pr.Branch.String != "" && pr.ChecksRollupState.String == "FAILURE" {
			for _, id := range ids {
				if err := h.observeDraftCIStall(ctx, id, pr); err != nil {
					slog.Warn("draft required CI recovery observation failed", "issue_id", uuidToString(id), "pr_id", uuidToString(pr.ID), "err", err)
				}
			}
		}
	}
	for _, id := range ids {
		h.tryCIReviewHandoff(ctx, id, prID, unavailable)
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
			h.tryCIReviewHandoff(ctx, issueID, pr.ID, false)
			if pr.State == "draft" && pr.Branch.String != "" && pr.ChecksRollupState.String == "FAILURE" {
				h.PRRefresh.Enqueue(pr.InstallationID, pr.RepoOwner, pr.RepoName, pr.PrNumber)
			}
		} else {
			h.PRRefresh.Enqueue(pr.InstallationID, pr.RepoOwner, pr.RepoName, pr.PrNumber)
		}
	}
}

func (h *Handler) tryCIReviewHandoff(ctx context.Context, issueID, prID pgtype.UUID, unavailable bool) {
	err := h.handoffGreenPR(ctx, issueID, prID, unavailable)
	_, declined := service.AdmissionReason(err)
	if err != nil && !declined && !errors.Is(err, pgx.ErrNoRows) && !errors.Is(err, service.ErrDuplicatePendingTask) {
		slog.Warn("CI review handoff failed", "issue_id", uuidToString(issueID), "pr_id", uuidToString(prID), "err", err)
	}
}

func (h *Handler) handoffGreenPR(ctx context.Context, issueID, prID pgtype.UUID, unavailable bool) error {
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
		(!unavailable && (pr.HeadSha != pr.SnapshotHeadSha || !pr.SnapshotFetchedAt.Valid ||
			time.Since(pr.SnapshotFetchedAt.Time) > ghsnapshot.StaleThreshold)) ||
		(pr.State != "open" && pr.State != "draft") {
		return err
	}
	ws, err := h.Queries.GetWorkspace(ctx, issue.WorkspaceID)
	if err != nil || !githubFeaturesEnabled(ws) {
		return err
	}
	if ready, err := ciReviewAvailable(ctx, h.DB, h.Queries, issue, pr); err != nil || !ready {
		return err
	}
	ready := false
	if unavailable {
		err = errReviewCIWaiting
	} else {
		ready, err = h.livePRAllowsCIReview(ctx, pr)
	}
	timedOut := err != nil && !errors.Is(err, ghsnapshot.ErrHeadChanged) && pr.PrUpdatedAt.Valid &&
		time.Since(pr.PrUpdatedAt.Time) >= reviewCIWait && issue.AssigneeType.String == "agent" &&
		issue.AssigneeID.Valid && issue.AssigneeID != trigger.AgentID
	if !ready && !timedOut {
		if !unavailable && errors.Is(err, errReviewCIWaiting) {
			recorded, err := recordCIReviewDelay(ctx, h.DB, pr)
			if recorded {
				obsmetrics.ReviewCI.WithLabelValues("delayed").Inc()
			}
			return err
		}
		if unavailable {
			return nil
		}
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
	recipient := trigger.AgentID
	if timedOut {
		recipient = issue.AssigneeID
	}
	if _, err := q.LockAgentForTaskEnqueue(ctx, recipient); err != nil {
		return err
	}
	if err := q.LockRunAdmission(ctx, db.LockRunAdmissionParams{IssueID: issueID, AgentID: recipient}); err != nil {
		return err
	}
	current, err := q.LockIssueByIDForUpdate(ctx, issueID)
	if err != nil || current.Revision != issue.Revision {
		return err
	}
	snapshot, err := q.GetGitHubPRSnapshotForUpdate(ctx, prID)
	if err != nil || snapshot.HeadSha != pr.HeadSha || snapshot.State != pr.State ||
		snapshot.SnapshotFetchedAt != pr.SnapshotFetchedAt {
		return err
	}
	if ready, err := ciReviewAvailable(ctx, tx, q, current, pr); err != nil || !ready {
		return err
	}

	tasks := h.TaskService.ForIssueHandoffTransaction(tx)
	if timedOut {
		note := reviewCITimeoutNote(pr.PrNumber, pr.HeadSha)
		var sent bool
		if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM agent_task_queue WHERE issue_id=$1 AND handoff_note=$2)`, issueID, note).Scan(&sent); err != nil || sent {
			return err
		}
		task, err := tasks.EnqueueTaskForIssueWithHandoff(ctx, current, note, service.RunActor{})
		if err != nil {
			return err
		}
		recorded, err := recordCIReviewDelay(ctx, tx, pr)
		if err != nil {
			return err
		}
		if err := tx.Commit(ctx); err != nil {
			return err
		}
		if recorded {
			obsmetrics.ReviewCI.WithLabelValues("delayed").Inc()
		}
		h.TaskService.PublishCommittedIssueHandoff(ctx, task)
		return nil
	}

	updated, err := q.UpdateIssue(ctx, params)
	if err != nil {
		return err
	}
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

	resp := h.issueWithDeadline(ctx, updated, h.getIssuePrefix(ctx, issue.WorkspaceID))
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

// Share a receipt across snapshot callbacks and the timeout handoff, including across replicas.
func recordCIReviewDelay(ctx context.Context, conn dbExecutor, pr db.GithubPullRequest) (bool, error) {
	tag, err := conn.Exec(ctx, `INSERT INTO pr_ci_review_delay (pull_request_id, head_sha)
		SELECT id, $2 FROM github_pull_request WHERE id = $1 FOR KEY SHARE
		ON CONFLICT (pull_request_id, head_sha) DO NOTHING`, pr.ID, pr.HeadSha)
	return tag.RowsAffected() == 1, err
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
			OR (status='completed' AND (workflow_step=$4 OR handoff_note=$6) AND context->>'head_sha'=$3)
		)
	) AND NOT EXISTS (SELECT 1 FROM agent_review_pass WHERE pull_request_id=$2 AND head_sha=$3)
	AND NOT EXISTS (
		SELECT 1 FROM agent_review_verdict WHERE workspace_id=$5 AND pull_request_id=$2 AND changes_head_sha=$3
	)
	AND NOT EXISTS (
		SELECT 1 FROM comment WHERE issue_id=$1 AND question IS NOT NULL
			AND question_answered_at IS NULL AND deleted_at IS NULL
	) AND NOT issue_has_open_blockers($5::uuid, $1::uuid)`,
		issue.ID, pr.ID, pr.HeadSha, ciReviewStep, issue.WorkspaceID, ciReviewHandoffNote).Scan(&idle)
	return idle, err
}

func (h *Handler) livePRAllowsCIReview(ctx context.Context, pr db.GithubPullRequest) (bool, error) {
	if !h.PRRefresh.Enabled() {
		return false, nil
	}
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
	live, ready, err := h.liveReviewCI(ctx, pr.InstallationID, pr.RepoOwner, pr.RepoName, pr.PrNumber, pr.HeadSha)
	if err != nil || live == nil || live.HeadSHA != pr.HeadSha || live.Lifecycle == nil ||
		(live.Lifecycle.State != "open" && live.Lifecycle.State != "draft") {
		return false, err
	}
	firstLine, _, _ := strings.Cut(live.Body, "\n")
	if live.Labels == nil || strings.TrimSpace(firstLine) == "<!-- multica:review-wip -->" ||
		slices.ContainsFunc(live.Labels, func(label struct{ Name string }) bool {
			return strings.EqualFold(label.Name, "hold")
		}) {
		return false, nil
	}
	// A repository without required checks can have an empty snapshot
	// while CI is still starting. Automatic handoff needs a CI result.
	hasCI := slices.ContainsFunc(live.Contexts, func(check ghsnapshot.CheckContext) bool {
		return isReviewInput(check.Name)
	})
	if !ready || !hasCI {
		if live.Mergeable != "UNKNOWN" {
			return false, errReviewCIWaiting
		}
		return false, nil
	}
	return true, nil
}
