package service

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5/pgtype"
	"github.com/multica-ai/multica/server/internal/util"
	db "github.com/multica-ai/multica/server/pkg/db/generated"
)

// Read after fallback has settled. The watchdog never enqueues or moves work.
func (s *TaskService) noticeRuntimeStalls(ctx context.Context, now time.Time, scope pgtype.UUID) error {
	rows, err := s.Queries.ListRuntimeStalls(ctx, db.ListRuntimeStallsParams{AsOf: pgtype.Timestamptz{Time: now, Valid: true}, Scope: scope})
	if err != nil {
		return err
	}
	issueWaits := make(map[pgtype.UUID][]pgtype.UUID)
	var errs []error
	for _, row := range rows {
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
	case "queue":
		title = row.AgentName + " has waiting work"
		work := "Task " + util.UUIDToString(row.TaskID)
		if row.IssueID.Valid {
			work = row.IssueKey + " (task " + util.UUIDToString(row.TaskID) + ")"
		}
		body = work + " has waited at least 10 minutes without a start. Check runtime availability and capacity before retrying."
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
