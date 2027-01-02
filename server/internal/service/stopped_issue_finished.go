package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"
	"github.com/multica-ai/multica/server/internal/events"
	"github.com/multica-ai/multica/server/internal/util"
	db "github.com/multica-ai/multica/server/pkg/db/generated"
	"github.com/multica-ai/multica/server/pkg/protocol"
	"github.com/multica-ai/multica/server/pkg/taskfailure"
)

// A provider refusal or unsafe process state still needs operator action.
func finishedIssueNeedsOperator(task db.AgentTaskQueue) bool {
	switch taskfailure.Reason(task.FailureReason.String) {
	case taskfailure.ReasonAgentProviderContentFilter, taskfailure.ReasonProcessCleanupUnconfirmed, taskfailure.ReasonProcessCleanupBlocked:
		return true
	default:
		return false
	}
}

// RecoverFinishedIssue extends the existing stopped-issue check at completion.
// Its receipts live on the source and recovery runs; retries inherit context.
// The workspace's existing opt-in remains the kill switch.
func (s *IssueWakeupService) RecoverFinishedIssue(ctx context.Context, task db.AgentTaskQueue) error {
	if !task.IssueID.Valid || s.Tasks.TxStarter == nil {
		return nil
	}
	if finishedIssueNeedsOperator(task) && !humanCancelledDispatchCheck(task) {
		return nil
	}
	if task.TriggerEvidenceKind.String == "issue_wakeup" && isCommentDispatchFollowup(task.TriggerEvidenceRefID) {
		switch task.Status {
		case "completed", "failed", "cancelled":
			return s.recoverCommentDispatchFollowup(ctx, task)
		}
	}
	if task.Status != "completed" && task.Status != "failed" {
		return nil
	}
	q := s.Tasks.Queries
	issue, err := q.GetIssue(ctx, task.IssueID)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	ws, err := q.GetWorkspace(ctx, issue.WorkspaceID)
	if err != nil {
		return err
	}
	var settings map[string]json.RawMessage
	_ = json.Unmarshal(ws.Settings, &settings)
	if string(settings[WorkspaceSettingStoppedIssueCheck]) != "true" {
		return nil
	}
	target, err := resolveWakeTarget(ctx, q, issue)
	if err != nil || !target.Agent.ID.Valid {
		return err
	}
	tx, err := s.Tasks.TxStarter.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	q = q.WithTx(tx)
	// Match enqueue's agent-before-issue lock order. The issue lock serializes
	// simultaneous terminal deliveries and wait registration.
	if _, err = q.LockAgentForTaskEnqueue(ctx, target.Agent.ID); err != nil {
		return err
	}
	if err = lockRunAdmission(ctx, q, issue.ID, target.Agent.ID); err != nil {
		return err
	}
	current, err := q.LockWakeupIssue(ctx, issue.ID)
	if err != nil {
		return err
	}
	if current.AssigneeID != issue.AssigneeID || current.AssigneeType != issue.AssigneeType {
		return nil
	}
	// Todo requires a work run by the current agent. A comment alone
	// does not start work, even if the original comment was deleted.
	todoAfterRun := current.Status == "todo" && target.Type == "agent" && target.Agent.ID == task.AgentID
	if (current.Status != "in_progress" && !todoAfterRun) || current.TriageState.Valid {
		return nil
	}
	var eligible bool
	// The last finished run owns recovery, even when runs finish out of creation order.
	// A recovery must never recover itself.
	err = tx.QueryRow(ctx, `
		SELECT id=$2 AND status IN ('completed','failed')
		  AND NOT COALESCE(starts_with(handoff_note, $3),false)
		  AND NOT (COALESCE(context,'{}'::jsonb) ?| ARRAY['stopped_issue_recovered','stopped_issue_recovery'])
		  AND (NOT $4::boolean
		    OR (trigger_comment_id IS NULL AND trigger_evidence_kind IS DISTINCT FROM 'comment')
		    OR EXISTS (
		      SELECT 1 FROM agent_task_queue prior
		      WHERE prior.issue_id=source.issue_id AND prior.agent_id=source.agent_id
		        AND prior.status IN ('completed','failed')
		        AND prior.trigger_comment_id IS NULL AND prior.trigger_evidence_kind IS DISTINCT FROM 'comment'
		    ))
		FROM agent_task_queue source WHERE issue_id=$1
		ORDER BY completed_at DESC NULLS LAST,id DESC LIMIT 1`, issue.ID, task.ID, stoppedIssueNotePrefix, todoAfterRun).Scan(&eligible)
	if err != nil || !eligible {
		return err
	}
	pending, err := q.HasPendingResumeForIssue(ctx, db.HasPendingResumeForIssueParams{IssueID: issue.ID, WorkspaceID: issue.WorkspaceID})
	if err != nil || pending {
		return err
	}
	var children bool
	err = tx.QueryRow(ctx, "SELECT EXISTS(SELECT 1 FROM issue c WHERE c.parent_issue_id=$1 AND c.workspace_id=$2 AND c.status NOT IN ('done','cancelled') AND NOT EXISTS(SELECT 1 FROM issue_status st WHERE st.workspace_id=c.workspace_id AND st.key=c.status AND st.category IN ('done','closed')))", issue.ID, issue.WorkspaceID).Scan(&children)
	if err != nil || children {
		return err
	}
	tasks := s.Tasks.ForIssueHandoffTransaction(tx)
	note := fmt.Sprintf("%s run %s ended with status %s and no next step. Continue using the current workflow, or record the durable wait that prevents progress.", stoppedIssueNotePrefix, util.UUIDToString(task.ID), task.Status)
	var next db.AgentTaskQueue
	if target.Type == "squad" {
		next, err = tasks.EnqueueTaskForSquadLeaderWithHandoff(ctx, current, target.Agent.ID, target.SquadID, note, RunActor{})
	} else {
		next, err = tasks.EnqueueTaskForIssueWithHandoff(ctx, current, note, RunActor{})
	}
	if _, declined := AdmissionReason(err); declined {
		return nil
	}
	if errors.Is(err, ErrDuplicatePendingTask) || errors.Is(err, ErrProjectAccessDenied) {
		return nil
	}
	if err != nil {
		return err
	}
	_, err = tx.Exec(ctx, "UPDATE agent_task_queue SET context=COALESCE(context,'{}'::jsonb) || jsonb_build_object(CASE WHEN id=$1 THEN 'stopped_issue_recovered' ELSE 'stopped_issue_recovery' END,true) WHERE id IN ($1,$2)", task.ID, next.ID)
	if err != nil {
		return err
	}
	if err = tx.Commit(ctx); err != nil {
		return err
	}
	s.Tasks.PublishCommittedIssueHandoff(ctx, next)
	return nil
}

// ForIssueHandoffTransaction uses ordinary task admission inside the caller's
// transaction. The caller publishes the queued run only after committing.
func (s *TaskService) ForIssueHandoffTransaction(tx pgx.Tx) *TaskService {
	tasks := NewTaskService(s.Queries.WithTx(tx), tx, nil, events.New())
	tasks.FeatureFlags = s.FeatureFlags
	tasks.Composio = s.Composio
	tasks.AgentSecrets = s.AgentSecrets
	tasks.RecordMemberActivity = s.RecordMemberActivity
	return tasks
}

func (s *TaskService) PublishCommittedIssueHandoff(ctx context.Context, task db.AgentTaskQueue) {
	s.broadcastTaskEvent(ctx, protocol.EventTaskQueued, task)
	s.NotifyTaskEnqueued(ctx, task)
}
