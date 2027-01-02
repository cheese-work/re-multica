package service

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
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
			needsAction := false
			if row.PrimaryUnavailable {
				agent, err := q.GetAgent(ctx, row.AgentID)
				if errors.Is(err, pgx.ErrNoRows) {
					continue
				}
				if err != nil {
					return fmt.Errorf("get queue stall agent: %w", err)
				}
				backup, err := s.backupRuntime(ctx, q, agent, nil)
				if err != nil {
					return fmt.Errorf("select queue stall backup: %w", err)
				}
				needsAction = !backup.Valid
			}
			if row.CanOpen || needsAction {
				stalled = append(stalled, row.AgentID)
			}
			if needsAction {
				action = append(action, row.AgentID)
				actionStats[row.AgentID] = row
			}
		}
		// Snapshot discarded members before this tick clears ordinary incidents.
		orphans, err := q.ListOrphanedMachineQueueMembers(ctx, scope)
		if err != nil {
			return err
		}
		changes, err := q.SyncRuntimeQueueIncidents(ctx, db.SyncRuntimeQueueIncidentsParams{
			Scope: scope, StalledAgentIds: stalled, ActionAgentIds: action, WaitingAgentIds: waiting,
		})
		if err != nil {
			return err
		}
		for _, orphan := range orphans {
			if err := settleMachineQueueMember(ctx, q, &pending, orphan.WorkspaceID, orphan.MemberKey, "queue/recovered"); err != nil {
				return err
			}
		}
		// Register everybody waiting on the machine before resolving any member.
		for _, change := range changes {
			if change.CTransition == "action" {
				if err := s.deliverQueueAction(ctx, q, &pending, change, actionStats[change.AgentID]); err != nil {
					return err
				}
			}
		}
		for _, change := range changes {
			if change.CTransition != "action" {
				if err := recoverQueueNotice(ctx, q, &pending, change); err != nil {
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

func (s *TaskService) deliverQueueAction(ctx context.Context, q *db.Queries, pending *inbox.Deferred, change db.SyncRuntimeQueueIncidentsRow, queue db.ListRuntimeStallsRow) error {
	if !change.RuntimeOwnerID.Valid {
		return nil
	}
	detail := map[string]string{
		"runtime_stall": "queue/stalled", "agent_id": util.UUIDToString(change.AgentID),
		"incident_id": util.UUIDToString(change.IncidentID), "runtime_id": util.UUIDToString(change.RuntimeID),
	}
	wait, machineKey, err := s.queueActionMachineFacts(ctx, q, change)
	if err != nil {
		return err
	}
	if wait != nil {
		snapshot, err := json.Marshal(wait)
		if err != nil {
			return err
		}
		detail["machine_queue_wait"] = string(snapshot)
	}
	details, err := json.Marshal(detail)
	if err != nil {
		return err
	}
	action := fmt.Sprintf("Resume %q on its runtime page.", change.RuntimeName)
	if change.RuntimeOffline {
		action = fmt.Sprintf("Reconnect the machine running %q, then check its runtime page.", change.RuntimeName)
	}
	title := change.AgentName + "'s queue is stalled"
	body := queueStalledNoticeBody(action, queue.QueuedCount, queue.OldestQueuedAt.Time, queue.UnknownAuthorReviewCount)
	id, restoreErr := q.RestoreRuntimeQueueNotice(ctx, db.RestoreRuntimeQueueNoticeParams{
		WorkspaceID: change.WorkspaceID, RecipientID: change.RuntimeOwnerID,
		IncidentID: util.UUIDToString(change.IncidentID), Title: title, Body: body, Details: details,
	})
	if restoreErr == nil {
		publishQueueNoticeChange(pending, protocol.EventInboxUnread, change.WorkspaceID, id, change.RuntimeOwnerID)
		return nil
	}
	if !errors.Is(restoreErr, pgx.ErrNoRows) {
		return restoreErr
	}
	if change.LegacyIncident {
		id, err := q.AdoptLegacyRuntimeQueueNotice(ctx, db.AdoptLegacyRuntimeQueueNoticeParams{
			WorkspaceID: change.WorkspaceID, RecipientID: change.RuntimeOwnerID,
			AgentID: util.UUIDToString(change.AgentID), Title: title, Body: body, Details: details,
		})
		if err == nil {
			publishQueueNoticeChange(pending, protocol.EventInboxUnread, change.WorkspaceID, id, change.RuntimeOwnerID)
			return nil
		}
		if !errors.Is(err, pgx.ErrNoRows) {
			return err
		}
	}
	if machineKey != "" && change.IncidentID.Valid {
		const stalled = "queue/stalled"
		memberKey := "queue_member_" + util.UUIDToString(change.IncidentID)
		display, err := json.Marshal(map[string]string{
			"runtime_id": detail["runtime_id"], "machine_queue_wait": detail["machine_queue_wait"],
		})
		if err != nil {
			return err
		}
		oldest, count := queue.OldestQueuedAt.Time, queue.QueuedCount
		if wait != nil && wait.Oldest != nil && wait.Waiting > count {
			oldest, count = *wait.Oldest, wait.Waiting
		}
		body = queueStalledNoticeBody(action, count, oldest, queue.UnknownAuthorReviewCount)
		rows, err := q.UpdateMachineQueueNotice(ctx, db.UpdateMachineQueueNoticeParams{
			WorkspaceID: change.WorkspaceID, RecipientID: change.RuntimeOwnerID,
			MachineKey: machineKey, MemberKey: memberKey, Phase: stalled,
			DisplayDetails: display, StalledBody: body.String,
		})
		if err != nil {
			return err
		}
		if len(rows) > 0 {
			if rows[0].Reopened {
				publishQueueNoticeChange(pending, protocol.EventInboxUnread, change.WorkspaceID, rows[0].ID, change.RuntimeOwnerID)
			}
			return nil
		}
		title = "Machine queue is stalled"
		detail["machine_queue_key"] = machineKey
		detail[memberKey] = stalled
		details, err = json.Marshal(detail)
		if err != nil {
			return err
		}
	}
	_, _, err = inbox.Deliver(ctx, q, pending, inbox.Notification{Params: db.CreateInboxItemParams{
		ID: dbid.NewV7(), WorkspaceID: change.WorkspaceID, RecipientType: string(publicapiv1.ActorMember),
		RecipientID: change.RuntimeOwnerID, Type: inbox.TypeRuntimeQueueNotice, Severity: "attention",
		Title: title, Details: details, Body: body, ActorType: pgtype.Text{String: "system", Valid: true},
	}})
	return err
}

func queueStalledNoticeBody(action string, count int64, oldest time.Time, unknownAuthors int64) pgtype.Text {
	body := fmt.Sprintf("%s Waiting runs: %d. Oldest queued since %s.", action, count, oldest.UTC().Format(time.RFC3339))
	if unknownAuthors > 0 {
		body += fmt.Sprintf(" Queued reviews with an unknown author lab: %d.", unknownAuthors)
	}
	return pgtype.Text{String: body, Valid: true}
}

func (s *TaskService) queueActionMachineFacts(ctx context.Context, q *db.Queries, change db.SyncRuntimeQueueIncidentsRow) (*RuntimeQueueWait, string, error) {
	runtimes, err := q.ListAgentRuntimes(ctx, change.WorkspaceID)
	if err != nil {
		return nil, "", err
	}
	var key string
	for _, rt := range runtimes {
		if rt.ID == change.RuntimeID {
			key = runtimeQueueMachineKey(rt)
			break
		}
	}
	if key == "" {
		return nil, "", nil
	}
	// Keep the host identifier out of the inbox payload.
	machineKey := fmt.Sprintf("%x", sha256.Sum256([]byte(key)))
	var machine []db.AgentRuntime
	for _, rt := range runtimes {
		if runtimeQueueMachineKey(rt) != key {
			continue
		}
		if !RuntimeAllowsUser(rt, change.RuntimeOwnerID) {
			return nil, machineKey, nil
		}
		machine = append(machine, rt)
	}
	waits, err := RuntimeQueueWaits(ctx, q, machine, func(rt db.AgentRuntime) RuntimeQueueReport {
		if s.ReadRuntimeQueueReport == nil {
			return RuntimeQueueReport{}
		}
		return s.ReadRuntimeQueueReport(ctx, rt)
	})
	return waits[change.RuntimeID], machineKey, err
}

func recoverQueueNotice(ctx context.Context, q *db.Queries, pending *inbox.Deferred, change db.SyncRuntimeQueueIncidentsRow) error {
	if change.IncidentID.Valid {
		memberKey := "queue_member_" + util.UUIDToString(change.IncidentID)
		if err := settleMachineQueueMember(ctx, q, pending, change.WorkspaceID, memberKey, "queue/"+change.CTransition); err != nil {
			return err
		}
	}
	title, body := change.AgentName+"'s queue stall cleared", "No eligible run has been waiting for 10 minutes."
	if change.CTransition == "action_done" {
		title, body = change.AgentName+"'s runtime is ready", "Queued runs are still waiting to start."
	}
	rows, err := q.RecoverRuntimeQueueNotice(ctx, db.RecoverRuntimeQueueNoticeParams{
		WorkspaceID: change.WorkspaceID, AgentID: util.UUIDToString(change.AgentID),
		IncidentID: change.IncidentID, Title: title, Phase: "queue/" + change.CTransition,
		Body: pgtype.Text{String: body, Valid: true},
	})
	if err != nil {
		return err
	}
	for _, row := range rows {
		publishQueueNoticeChange(pending, protocol.EventInboxRead, change.WorkspaceID, row.ID, row.RecipientID)
	}
	return nil
}

func settleMachineQueueMember(ctx context.Context, q *db.Queries, pending *inbox.Deferred, workspaceID pgtype.UUID, memberKey, phase string) error {
	rows, err := q.UpdateMachineQueueNotice(ctx, db.UpdateMachineQueueNoticeParams{
		WorkspaceID: workspaceID, MemberKey: memberKey, Phase: phase, DisplayDetails: []byte("{}"),
	})
	if err != nil {
		return err
	}
	for _, row := range rows {
		if row.Settled {
			publishQueueNoticeChange(pending, protocol.EventInboxRead, workspaceID, row.ID, row.RecipientID)
		}
	}
	return nil
}

func publishQueueNoticeChange(pending *inbox.Deferred, eventType string, workspace, item, recipient pgtype.UUID) {
	pending.Publish(events.Event{
		Type: eventType, WorkspaceID: util.UUIDToString(workspace), ActorType: "system",
		Payload: map[string]any{"item_id": util.UUIDToString(item), "recipient_id": util.UUIDToString(recipient)},
	})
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
