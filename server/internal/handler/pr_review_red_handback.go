package handler

import (
	"context"
	"errors"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/multica-ai/multica/server/internal/service"
	db "github.com/multica-ai/multica/server/pkg/db/generated"
)

var errRecoveryStopped = errors.New("automatic recovery blocked by member Stop")

// Use the last started run on the PR branch as the author agent. The review
// step is assigned to the reviewer and is not the author of the draft.
func (h *Handler) returnRedReviewToAuthor(ctx context.Context, issue db.Issue, pr db.ListPullRequestsByIssueRow, review db.AgentTaskQueue) (bool, error) {
	var author pgtype.UUID
	err := h.DB.QueryRow(ctx, `SELECT agent_id FROM agent_task_queue
		WHERE issue_id=$1 AND branch_name=$2 AND agent_id<>$3 AND started_at IS NOT NULL
		ORDER BY started_at DESC,id DESC LIMIT 1`, issue.ID, pr.Branch, review.AgentID).Scan(&author)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	tx, err := h.beginWakeupWrite(ctx)
	if err != nil {
		return false, err
	}
	defer tx.Rollback(ctx)
	q := h.Queries.WithTx(tx)
	if _, err = q.LockAgentForTaskEnqueue(ctx, author); err != nil {
		return false, err
	}
	if err = q.LockRunAdmission(ctx, db.LockRunAdmissionParams{IssueID: issue.ID, AgentID: author}); err != nil {
		return false, err
	}
	current, err := q.LockIssueByIDForUpdate(ctx, issue.ID)
	if err != nil || current.Revision != issue.Revision || current.Status != ciReviewStep {
		return false, err
	}
	snapshot, err := q.GetGitHubPRSnapshotForUpdate(ctx, pr.ID)
	if err != nil || snapshot.HeadSha != pr.HeadSha || snapshot.SnapshotFetchedAt != pr.SnapshotFetchedAt ||
		(snapshot.State != "open" && snapshot.State != "draft") {
		return false, err
	}
	allowed, err := service.RecoveryAllowed(ctx, tx, issue.ID, author)
	if err != nil {
		return false, err
	}
	if !allowed {
		return false, errRecoveryStopped
	}
	note := reviewCITimeoutNote(pr.PrNumber, pr.HeadSha)
	var sent, runnable bool
	err = tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM agent_task_queue WHERE issue_id=$1 AND handoff_note=$2),
		NOT EXISTS(SELECT 1 FROM agent_task_queue WHERE issue_id=$1 AND agent_id=$3
			AND status IN ('queued','dispatched','running','waiting_local_directory','deferred'))
		AND NOT issue_has_open_blockers($4::uuid,$1::uuid)
		AND NOT EXISTS(SELECT 1 FROM comment WHERE issue_id=$1 AND question IS NOT NULL
			AND question_answered_at IS NULL AND deleted_at IS NULL)`,
		issue.ID, note, author, issue.WorkspaceID).Scan(&sent, &runnable)
	if err != nil || sent || !runnable {
		return sent, err
	}
	current.AssigneeID = author
	current.AssigneeType = pgtype.Text{String: "agent", Valid: true}
	tasks := h.TaskService.ForIssueHandoffTransaction(tx)
	task, err := tasks.EnqueueTaskForIssueWithHandoff(ctx, current, note, service.RunActor{UserID: review.OriginatorUserID, AttributionOnly: true})
	if _, declined := service.AdmissionReason(err); declined || errors.Is(err, service.ErrDuplicatePendingTask) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if err := tx.Commit(ctx); err != nil {
		return false, err
	}
	h.TaskService.PublishCommittedIssueHandoff(ctx, task)
	return true, nil
}
