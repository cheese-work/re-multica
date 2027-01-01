package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/multica-ai/multica/server/internal/inbox"
	"github.com/multica-ai/multica/server/internal/util"
	db "github.com/multica-ai/multica/server/pkg/db/generated"
	"github.com/multica-ai/multica/server/pkg/dbid"
	publicapiv1 "github.com/multica-ai/multica/server/pkg/publicapi/v1"
)

// Read after fallback has settled. The watchdog never enqueues or moves work.
func (s *TaskService) noticeRuntimeStalls(ctx context.Context, now time.Time, scope pgtype.UUID) error {
	rows, err := s.syncQueueStalls(ctx, now, scope)
	if err != nil {
		return err
	}
	issueWaits := make(map[pgtype.UUID][]pgtype.UUID)
	var errs []error
	for _, row := range rows {
		if row.Cause == "queue" {
			continue
		}
		if checksIssueWait(row.Cause) {
			issueWaits[row.WorkspaceID] = append(issueWaits[row.WorkspaceID], row.IssueID)
			continue
		}
		if err := s.sendStall(ctx, row); err != nil {
			errs = append(errs, err)
		}
	}
	wakeups := IssueWakeupService{Tasks: s}
	for ws, ids := range issueWaits {
		stranded, err := wakeups.strandedIssues(ctx, ws, ids)
		if err != nil {
			errs = append(errs, err)
			continue
		}
		for _, row := range rows {
			if row.WorkspaceID != ws || !checksIssueWait(row.Cause) {
				continue
			}
			if _, ok := stranded[row.IssueID]; ok {
				if err := s.sendStall(ctx, row); err != nil {
					errs = append(errs, err)
				}
			}
		}
	}
	return errors.Join(errs...)
}

// Serialize the snapshot and transitions so overlapping watchdog ticks cannot
// send duplicate notices or apply an older queue snapshot after a newer one.
func (s *TaskService) syncQueueStalls(ctx context.Context, now time.Time, scope pgtype.UUID) ([]db.ListRuntimeStallsRow, error) {
	var rows []db.ListRuntimeStallsRow
	var pending inbox.Deferred
	err := s.runInTx(ctx, func(q *db.Queries) error {
		if err := q.LockProviderOutageNotice(ctx, db.LockProviderOutageNoticeParams{
			WorkspaceID: pgtype.UUID{Valid: true}, Provider: "runtime-queue-watchdog",
		}); err != nil {
			return err
		}
		var err error
		rows, err = q.ListRuntimeStalls(ctx, db.ListRuntimeStallsParams{
			AsOf: pgtype.Timestamptz{Time: now, Valid: true}, Scope: scope,
		})
		if err != nil {
			return err
		}
		waiting := make([]pgtype.UUID, 0)
		stalled := make([]pgtype.UUID, 0)
		queueStats := make(map[pgtype.UUID]db.ListRuntimeStallsRow)
		for _, row := range rows {
			if row.Cause != "queue" {
				continue
			}
			waiting = append(waiting, row.AgentID)
			if row.CanOpen {
				stalled = append(stalled, row.AgentID)
				queueStats[row.AgentID] = row
			}
		}
		changes, err := q.SyncRuntimeQueueIncidents(ctx, db.SyncRuntimeQueueIncidentsParams{
			Scope: scope, StalledAgentIds: stalled, WaitingAgentIds: waiting,
		})
		if err != nil || len(changes) == 0 {
			return err
		}
		recipients, err := listStuckWorkOwners(ctx, q, scope)
		if err != nil {
			return err
		}
		byWorkspace := make(map[pgtype.UUID][]pgtype.UUID)
		for _, recipient := range recipients {
			byWorkspace[recipient.WorkspaceID] = append(byWorkspace[recipient.WorkspaceID], recipient.UserID)
		}
		for _, change := range changes {
			for _, recipient := range byWorkspace[change.WorkspaceID] {
				if err := deliverQueueStall(ctx, q, &pending, change, queueStats[change.AgentID], recipient); err != nil {
					return err
				}
			}
		}
		return nil
	})
	if err == nil {
		pending.Flush(s.Bus)
	}
	return rows, err
}

func deliverQueueStall(ctx context.Context, q *db.Queries, pending *inbox.Deferred, change db.SyncRuntimeQueueIncidentsRow, queue db.ListRuntimeStallsRow, recipient pgtype.UUID) error {
	title := change.AgentName + "'s queue stall cleared"
	body := "No eligible run has been waiting for 10 minutes."
	severity, phase := "info", "recovered"
	if change.Opened {
		title = change.AgentName + "'s queue is stalled"
		body = fmt.Sprintf("Waiting runs: %d. Oldest queued since %s. Work has waited without a start while capacity is available. Queued reviews with an unknown author lab: %d.",
			queue.QueuedCount, queue.OldestQueuedAt.Time.UTC().Format(time.RFC3339), queue.UnknownAuthorReviewCount)
		severity, phase = "attention", "stalled"
	}
	details, _ := json.Marshal(map[string]string{"runtime_stall": "queue/" + phase, "agent_id": util.UUIDToString(change.AgentID)})
	_, _, err := inbox.Deliver(ctx, q, pending, inbox.Notification{Params: db.CreateInboxItemParams{
		ID: dbid.NewV7(), WorkspaceID: change.WorkspaceID, RecipientType: string(publicapiv1.ActorMember), RecipientID: recipient,
		Type: inbox.TypeRuntimeQueueNotice, Severity: severity, Title: title, Details: details,
		Body: pgtype.Text{String: body, Valid: true}, ActorType: pgtype.Text{String: "system", Valid: true},
	}})
	return err
}

// NoticeReviewWithoutRuntime tells workspace managers once per reviewed subject.
func (s *TaskService) NoticeReviewWithoutRuntime(ctx context.Context, issue db.Issue, subject, body string) error {
	return s.noticeRuntimeManagers(ctx, issue.WorkspaceID, issue.ID, "task_failed", "review_runtime_wait",
		util.UUIDToString(issue.ID)+"/"+subject, "Review has no eligible runtime", body)
}

// NoticeReviewClaimFailing tells workspace managers once per review run that it
// keeps failing before it can start, and why. The mark commits with the inbox
// rows and stays on the run, so a manager who deletes the notice does not get it
// again. It holds the run ID because a retry copies the context of its parent.
func (s *TaskService) NoticeReviewClaimFailing(ctx context.Context, issue db.Issue, taskID pgtype.UUID, reason string) error {
	return s.noticeRuntimeManagers(ctx, issue.WorkspaceID, issue.ID, "task_failed", "review_claim_failing", util.UUIDToString(taskID),
		"Review cannot start", "A queued review failed at least 3 times before it could start. It stays queued and retries. Last reason: "+reason,
		func(tx pgx.Tx) (bool, error) {
			tag, err := tx.Exec(ctx, `UPDATE agent_task_queue
				SET context=COALESCE(context,'{}'::jsonb) || jsonb_build_object('review_claim_notified',id)
				WHERE id=$1 AND context->>'review_claim_notified' IS DISTINCT FROM id::text`, taskID)
			return tag.RowsAffected() == 1, err
		})
}

func checksIssueWait(cause string) bool {
	return cause == "review" || cause == "issue_cancelled"
}

func (s *IssueWakeupService) strandedIssues(ctx context.Context, ws pgtype.UUID, ids []pgtype.UUID) (map[pgtype.UUID][]string, error) {
	tx, err := s.Tasks.TxStarter.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback(ctx)
	return s.withoutEffectiveWait(ctx, tx, ws, ids)
}

func (s *TaskService) sendStall(ctx context.Context, row db.ListRuntimeStallsRow) error {
	var title, body string
	switch row.Cause {
	case "cancel":
		title = row.AgentName + " has repeated cancellations"
		body = "At least three runs were cancelled in 30 minutes with no completion since the first cancellation. Check the agent's run history and stop the source of cancellations before retrying."
	case "issue_cancelled":
		title = row.IssueKey + " is stalled after a cancelled run"
		body = "The issue is in progress and its latest run was cancelled. Check the run history and decide whether to retry or move the issue."
	case "review":
		title = row.IssueKey + " is waiting for review"
		body = "No review run is queued or active after 10 minutes. Check the workflow reviewer assignment and retry the handoff."
	default:
		return fmt.Errorf("unknown runtime stall %q", row.Cause)
	}
	return s.noticeRuntimeManagers(ctx, row.WorkspaceID, row.IssueID, "task_failed", "runtime_stall", row.Cause+"/"+row.Incident, title, body)
}
