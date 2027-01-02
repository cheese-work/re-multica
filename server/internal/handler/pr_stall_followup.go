package handler

import (
	"context"
	"errors"
	"log/slog"

	"github.com/jackc/pgx/v5/pgtype"
	"github.com/multica-ai/multica/server/internal/service"
	db "github.com/multica-ai/multica/server/pkg/db/generated"
)

// Lock agent before issue as normal task admission does. Both CI observations
// share the author hand-back note when they concern the same red head.
func (h *Handler) queuePRStallFollowup(ctx context.Context, issue db.Issue, pr db.GithubPullRequest, target pgtype.UUID, note string, eligible func(dbExecutor) (bool, error)) error {
	tx, err := h.beginWakeupWrite(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	q := h.Queries.WithTx(tx)
	if _, err := q.LockAgentForTaskEnqueue(ctx, target); err != nil {
		return err
	}
	if err := q.LockRunAdmission(ctx, db.LockRunAdmissionParams{IssueID: issue.ID, AgentID: target}); err != nil {
		return err
	}
	current, err := q.LockIssueByIDForUpdate(ctx, issue.ID)
	if err != nil || current.Revision != issue.Revision {
		return err
	}
	snapshot, err := q.GetGitHubPRSnapshotForUpdate(ctx, pr.ID)
	if err != nil || snapshot.HeadSha != pr.HeadSha || snapshot.State != pr.State ||
		snapshot.SnapshotFetchedAt != pr.SnapshotFetchedAt {
		return err
	}
	ready, err := eligible(tx)
	if err != nil || !ready {
		return err
	}
	allowed, err := service.RecoveryAllowed(ctx, tx, issue.ID, target)
	if err != nil || !allowed {
		return err
	}
	var sent bool
	if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM agent_task_queue WHERE issue_id=$1 AND handoff_note=$2)`,
		issue.ID, note).Scan(&sent); err != nil || sent {
		return err
	}
	current.AssigneeID = target
	current.AssigneeType = pgtype.Text{String: "agent", Valid: true}
	task, err := h.TaskService.ForIssueHandoffTransaction(tx).EnqueueTaskForIssueWithHandoff(ctx, current, note, service.RunActor{})
	if reason, declined := service.AdmissionReason(err); declined {
		slog.Info("PR stall follow-up declined", "issue_id", uuidToString(issue.ID),
			"pr_id", uuidToString(pr.ID), "head_sha", pr.HeadSha, "reason", reason)
		return nil
	}
	if errors.Is(err, service.ErrDuplicatePendingTask) {
		return nil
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
