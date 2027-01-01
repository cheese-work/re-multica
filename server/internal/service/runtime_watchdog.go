package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5/pgtype"
	"github.com/multica-ai/multica/server/internal/events"
	"github.com/multica-ai/multica/server/internal/inbox"
	"github.com/multica-ai/multica/server/internal/util"
	db "github.com/multica-ai/multica/server/pkg/db/generated"
	"github.com/multica-ai/multica/server/pkg/dbid"
	"github.com/multica-ai/multica/server/pkg/protocol"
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
		action := make([]pgtype.UUID, 0)
		actionStats := make(map[pgtype.UUID]db.ListRuntimeStallsRow)
		for _, row := range rows {
			if row.Cause != "queue" {
				continue
			}
			waiting = append(waiting, row.AgentID)
			if row.CanOpen || row.NeedsResume {
				stalled = append(stalled, row.AgentID)
			}
			if row.NeedsResume {
				action = append(action, row.AgentID)
				actionStats[row.AgentID] = row
			}
		}
		changes, err := q.SyncRuntimeQueueIncidents(ctx, db.SyncRuntimeQueueIncidentsParams{
			Scope: scope, StalledAgentIds: stalled, ActionAgentIds: action, WaitingAgentIds: waiting,
		})
		if err != nil {
			return err
		}
		for _, change := range changes {
			if change.Opened {
				err = deliverQueueAction(ctx, q, &pending, change, actionStats[change.AgentID])
			} else {
				err = recoverQueueNotice(ctx, q, &pending, change)
			}
			if err != nil {
				return err
			}
		}
		return nil
	})
	if err == nil {
		pending.Flush(s.Bus)
	}
	return rows, err
}

func deliverQueueAction(ctx context.Context, q *db.Queries, pending *inbox.Deferred, change db.SyncRuntimeQueueIncidentsRow, queue db.ListRuntimeStallsRow) error {
	if !change.RuntimeOwnerID.Valid {
		return nil
	}
	details, _ := json.Marshal(map[string]string{
		"runtime_stall": "queue/stalled", "agent_id": util.UUIDToString(change.AgentID),
		"incident_id": util.UUIDToString(change.IncidentID),
	})
	_, _, err := inbox.Deliver(ctx, q, pending, inbox.Notification{Params: db.CreateInboxItemParams{
		ID: dbid.NewV7(), WorkspaceID: change.WorkspaceID, RecipientType: string(publicapiv1.ActorMember),
		RecipientID: change.RuntimeOwnerID, Type: inbox.TypeRuntimeQueueNotice, Severity: "attention",
		Title: change.AgentName + "'s queue is stalled", Details: details,
		Body: pgtype.Text{String: fmt.Sprintf("Resume the paused runtime from the agent page. Waiting runs: %d. Oldest queued since %s.",
			queue.QueuedCount, queue.OldestQueuedAt.Time.UTC().Format(time.RFC3339)), Valid: true},
		ActorType: pgtype.Text{String: "system", Valid: true},
	}})
	return err
}

func recoverQueueNotice(ctx context.Context, q *db.Queries, pending *inbox.Deferred, change db.SyncRuntimeQueueIncidentsRow) error {
	rows, err := q.RecoverRuntimeQueueNotice(ctx, db.RecoverRuntimeQueueNoticeParams{
		WorkspaceID: change.WorkspaceID, AgentID: util.UUIDToString(change.AgentID),
		IncidentID: change.IncidentID, Title: change.AgentName + "'s queue stall cleared",
	})
	if err != nil {
		return err
	}
	for _, row := range rows {
		pending.Publish(events.Event{
			Type: protocol.EventInboxRead, WorkspaceID: util.UUIDToString(change.WorkspaceID), ActorType: "system",
			Payload: map[string]any{"item_id": util.UUIDToString(row.ID), "recipient_id": util.UUIDToString(row.RecipientID)},
		})
	}
	return nil
}

// NoticeReviewWithoutRuntime tells workspace managers once per reviewed subject.
func (s *TaskService) NoticeReviewWithoutRuntime(ctx context.Context, issue db.Issue, subject, body string) error {
	return s.noticeRuntimeManagers(ctx, issue.WorkspaceID, issue.ID, "task_failed", "review_runtime_wait",
		util.UUIDToString(issue.ID)+"/"+subject, "Review has no eligible runtime", body)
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
