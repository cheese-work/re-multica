package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"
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
		runtimeIDs := make([]pgtype.UUID, 0)
		for _, row := range rows {
			if row.Cause == "queue" {
				runtimeIDs = append(runtimeIDs, row.RuntimeID)
			}
		}
		runtimes, err := q.GetAgentRuntimes(ctx, runtimeIDs)
		if err != nil {
			return err
		}
		keys := make(map[pgtype.UUID]string)
		for _, rt := range runtimes {
			keys[rt.ID] = runtimeQueueMachineKey(rt)
		}
		args := db.SyncRuntimeQueueIncidentsParams{Scope: scope, WaitingKeys: []string{}}
		machines := make(map[string]*queueStallMachine)
		for _, row := range rows {
			key := keys[row.RuntimeID]
			if row.Cause != "queue" || key == "" {
				continue
			}
			machine := machines[key]
			if machine == nil {
				machine = &queueStallMachine{runtime: row.RuntimeID, agents: make(map[pgtype.UUID]string)}
				machines[key] = machine
				args.WaitingKeys = append(args.WaitingKeys, key)
			}
			machine.agents[row.AgentID] = row.AgentName
			machine.unknownAuthorReviews += row.UnknownAuthorReviewCount
			machine.queued += row.QueuedCount
			if row.OldestQueuedAt.Valid && (!machine.oldest.Valid || row.OldestQueuedAt.Time.Before(machine.oldest.Time)) {
				machine.oldest = row.OldestQueuedAt
			}
			if row.CanOpen && !machine.opening {
				machine.opening = true
				machine.runtime = row.RuntimeID
				args.OpeningKeys = append(args.OpeningKeys, key)
				args.OpeningAgents = append(args.OpeningAgents, row.AgentID)
				args.OpeningWorkspaces = append(args.OpeningWorkspaces, row.WorkspaceID)
			}
		}
		for _, key := range args.OpeningKeys {
			names := make([]string, 0, len(machines[key].agents))
			for _, name := range machines[key].agents {
				names = append(names, name)
			}
			sort.Strings(names)
			args.OpeningSubjects = append(args.OpeningSubjects, strings.Join(names, ", "))
		}
		changes, err := q.SyncRuntimeQueueIncidents(ctx, args)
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
		facts := make(map[pgtype.UUID]map[pgtype.UUID]*RuntimeQueueWait)
		membersByMachine := make(map[string][]db.AgentRuntime)
		for _, change := range changes {
			if len(byWorkspace[change.WorkspaceID]) == 0 {
				continue
			}
			var wait *RuntimeQueueWait
			if machine := machines[change.MachineKey]; change.Opened && machine != nil {
				if facts[change.WorkspaceID] == nil {
					members, err := q.ListAgentRuntimes(ctx, change.WorkspaceID)
					if err != nil {
						return err
					}
					for _, rt := range members {
						key := runtimeQueueMachineKey(rt)
						membersByMachine[key] = append(membersByMachine[key], rt)
					}
					facts[change.WorkspaceID], err = RuntimeQueueWaits(ctx, q, members, func(rt db.AgentRuntime) RuntimeQueueReport {
						if s.ReadRuntimeQueueReport == nil {
							return RuntimeQueueReport{}
						}
						return s.ReadRuntimeQueueReport(ctx, rt)
					})
					if err != nil {
						return err
					}
				}
				wait = facts[change.WorkspaceID][machine.runtime]
				if wait != nil && wait.Reason == "" {
					wait = nil
				}
			}
			for _, recipient := range byWorkspace[change.WorkspaceID] {
				visibleWait, visibleMachine := wait, machines[change.MachineKey]
				for _, rt := range membersByMachine[change.MachineKey] {
					if !RuntimeAllowsUser(rt, recipient) {
						visibleWait, visibleMachine = nil, nil
						break
					}
				}
				if err := deliverQueueStall(ctx, q, &pending, change, visibleWait, visibleMachine, recipient); err != nil {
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

type queueStallMachine struct {
	runtime              pgtype.UUID
	agents               map[pgtype.UUID]string
	opening              bool
	unknownAuthorReviews int64
	queued               int64
	oldest               pgtype.Timestamptz
}

func deliverQueueStall(ctx context.Context, q *db.Queries, pending *inbox.Deferred, change db.SyncRuntimeQueueIncidentsRow, wait *RuntimeQueueWait, machine *queueStallMachine, recipient pgtype.UUID) error {
	title := "Queue stall cleared for " + change.AffectedAgents
	body := "No eligible run has been waiting for 10 minutes."
	severity, phase := "info", "recovered"
	details := map[string]string{"agent_id": util.UUIDToString(change.AgentID), "affected_agents": change.AffectedAgents}
	if change.Opened {
		title = "Queue stalled for " + change.AffectedAgents
		body = "Check the machine and its daemon to see why runs are waiting."
		severity, phase = "attention", "stalled"
	}
	if wait != nil {
		body = fmt.Sprintf("%s. Waiting runs: %d.", wait.Machine, wait.Waiting)
		if wait.Oldest != nil {
			body += " Oldest queued since " + wait.Oldest.UTC().Format(time.RFC3339) + "."
		}
		if wait.LastClaim != nil {
			body += " Last run taken at " + wait.LastClaim.UTC().Format(time.RFC3339) + "."
		}
		switch wait.Reason {
		case "old_daemon":
			body += " Cause unknown. Daemon " + wait.Version + " is too old to report why. Update it to a version that reports queue pauses."
		case "low_disk":
			body += " Low disk space. Resumes when disk space recovers."
		case "low_memory":
			body += " Low memory. Resumes when memory is available."
		case "update_hold":
			body += " Update in progress. Resumes when the update settles."
		case "offline":
			body += " Offline. Resumes when the daemon reconnects."
		case "paused":
			body += " Paused by an operator. Resumes when an operator resumes dispatch."
		case "busy":
			body += " All slots busy. Resumes when a slot opens."
		case "agent_busy":
			body += " The agent is busy. Resumes when its current work finishes."
		case "quota":
			body += " Provider quota hold. Resumes when the provider allows more work."
		default:
			body += " Cause unknown. Check the daemon for its status."
		}
		data, err := json.Marshal(wait)
		if err != nil {
			return err
		}
		details["machine_queue_wait"] = string(data)
	}
	if change.Opened && machine != nil {
		if wait == nil {
			body += fmt.Sprintf(" Waiting runs: %d.", machine.queued)
			if machine.oldest.Valid {
				body += " Oldest queued since " + machine.oldest.Time.UTC().Format(time.RFC3339) + "."
			}
		}
		body += fmt.Sprintf(" Queued reviews with an unknown author lab: %d.", machine.unknownAuthorReviews)
	}
	body += " Affected agents: " + change.AffectedAgents + "."
	details["runtime_stall"] = "queue/" + phase
	data, err := json.Marshal(details)
	if err != nil {
		return err
	}
	_, _, err = inbox.Deliver(ctx, q, pending, inbox.Notification{Params: db.CreateInboxItemParams{
		ID: dbid.NewV7(), WorkspaceID: change.WorkspaceID, RecipientType: string(publicapiv1.ActorMember), RecipientID: recipient,
		Type: inbox.TypeRuntimeQueueNotice, Severity: severity, Title: title, Details: data,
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
