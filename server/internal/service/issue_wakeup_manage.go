package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/multica-ai/multica/server/internal/util"
	db "github.com/multica-ai/multica/server/pkg/db/generated"
	"github.com/multica-ai/multica/server/pkg/dbid"
	"github.com/multica-ai/multica/server/pkg/protocol"
)

const maxWakeupCheckinRunes = 500

// lockManagedWakeup takes Save's lock order (workspace, issue, rule) and
// checks that member may manage the rule: its creator or a workspace admin.
func lockManagedWakeup(ctx context.Context, tx pgx.Tx, q *db.Queries, issueID, id, member pgtype.UUID) (db.Issue, db.IssueWakeup, error) {
	var workspace pgtype.UUID
	if err := tx.QueryRow(ctx, "SELECT w.id FROM workspace w JOIN issue i ON i.workspace_id=w.id WHERE i.id=$1 FOR KEY SHARE OF w", issueID).Scan(&workspace); err != nil {
		return db.Issue{}, db.IssueWakeup{}, err
	}
	issue, err := q.LockWakeupIssue(ctx, issueID)
	if err != nil {
		return issue, db.IssueWakeup{}, err
	}
	membership, err := q.GetMemberByUserAndWorkspace(ctx, db.GetMemberByUserAndWorkspaceParams{UserID: member, WorkspaceID: issue.WorkspaceID})
	if err != nil {
		return issue, db.IssueWakeup{}, ErrWakeupForbidden
	}
	w, err := q.LockIssueWakeup(ctx, id)
	if err != nil {
		return issue, w, err
	}
	if w.IssueID != issue.ID || w.WorkspaceID != issue.WorkspaceID {
		return issue, db.IssueWakeup{}, pgx.ErrNoRows
	}
	// System rules are changed on the issue's system rule, not as a person's rule.
	if w.SystemRule.Valid {
		return issue, db.IssueWakeup{}, ErrWakeupForbidden
	}
	if w.CreatedBy != member && membership.Role != "owner" && membership.Role != "admin" {
		return issue, db.IssueWakeup{}, ErrWakeupForbidden
	}
	return issue, w, nil
}

// Trigger ("wake now") queues one run of the rule immediately, as if its
// trigger had happened. It goes through ordinary dispatch, so it merges with
// a queued run and re-checks the creator's permission to invoke the agent. A
// rule someone turned off, or one the platform stopped for a loop or burst,
// must be turned on first.
// requestingAgent is the agent that asked on the member's behalf, if any.
func (s *IssueWakeupService) Trigger(ctx context.Context, issueID, id, member, requestingAgent pgtype.UUID) error {
	tx, err := s.Tasks.TxStarter.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	q := s.Tasks.Queries.WithTx(tx)
	issue, w, err := lockManagedWakeup(ctx, tx, q, issueID, id, member)
	if err != nil {
		return err
	}
	active, err := IssueAllowsWakeups(ctx, q, issue)
	if err != nil {
		return err
	}
	if !active {
		return fmt.Errorf("%w: issue is closed", ErrWakeupInput)
	}
	if w.DisabledAt.Valid {
		return fmt.Errorf("%w: turn the wakeup on first", ErrWakeupInput)
	}
	agent, err := q.GetAgentInWorkspace(ctx, db.GetAgentInWorkspaceParams{ID: w.AgentID, WorkspaceID: w.WorkspaceID})
	if err != nil {
		return ErrWakeupForbidden
	}
	if err = s.authorize(ctx, q, w.WorkspaceID, member, agent); err != nil {
		return err
	}
	var now time.Time
	if err = tx.QueryRow(ctx, "SELECT now()").Scan(&now); err != nil {
		return err
	}
	key := "manual:" + util.UUIDToString(dbid.NewV7())
	fields := map[string]any{"event_id": key, "requested_at": now.UTC().Format(time.RFC3339),
		"actor_type": "member", "actor_id": util.UUIDToString(member)}
	if requestingAgent.Valid {
		fields["requested_by_agent"] = util.UUIDToString(requestingAgent)
	}
	payload, _ := json.Marshal(fields)
	if _, err = q.RecordWakeupReceipt(ctx, db.RecordWakeupReceiptParams{ID: dbid.NewV7(), WakeupID: w.ID, Revision: w.Revision, EventKey: key, EventType: wakeupManualEventType, Payload: payload}); err != nil {
		return err
	}
	if err = tx.Commit(ctx); err != nil {
		return err
	}
	// Dispatch now rather than on the next tick; the scheduler retries if
	// this attempt loses a lock race.
	_ = s.dispatch(ctx, w)
	return nil
}

// Delete removes a rule and its pending inputs, and withdraws its runs that
// have not started. Started runs keep the ordinary Stop control, and their
// history stays in the run list.
func (s *IssueWakeupService) Delete(ctx context.Context, issueID, id, member pgtype.UUID) error {
	tx, err := s.Tasks.TxStarter.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	q := s.Tasks.Queries.WithTx(tx)
	if err := SetPATCancellationCaller(ctx, q, pgtype.UUID{}); err != nil {
		return err
	}
	_, w, err := lockManagedWakeup(ctx, tx, q, issueID, id, member)
	if err != nil {
		return err
	}
	tasks, err := q.CancelUnstartedWakeupTasks(ctx, util.UUIDToString(id))
	if err != nil {
		return err
	}
	if err = q.DeleteIssueWakeupReceipts(ctx, id); err != nil {
		return err
	}
	if err = q.DeleteIssueWakeup(ctx, db.DeleteIssueWakeupParams{ID: id, IssueID: issueID}); err != nil {
		return err
	}
	deletedAct, err := recordWakeupActivity(ctx, q, w, wakeupActivityDeleted, "member", member, nil)
	if err != nil {
		return err
	}
	if err = tx.Commit(ctx); err != nil {
		return err
	}
	s.publishWakeupActivities(deletedAct)
	for _, task := range tasks {
		s.Tasks.broadcastTaskEvent(ctx, protocol.EventTaskCancelled, task)
	}
	return nil
}

// CheckIn lets a run that found nothing to report end without a comment. The
// note is kept on the run (and shown with its wakeup rule, if it has one); run
// completion then skips the synthesized fallback comment. Only a running run
// that no member comment asked for can check in. id is optional: a run that no
// wakeup started has none.
func (s *IssueWakeupService) CheckIn(ctx context.Context, issueID, id, taskID pgtype.UUID, agentID string, note string) error {
	note = strings.TrimSpace(note)
	if note == "" || utf8.RuneCountInString(note) > maxWakeupCheckinRunes {
		return fmt.Errorf("%w: note must contain 1–%d characters", ErrWakeupInput, maxWakeupCheckinRunes)
	}
	tx, err := s.Tasks.TxStarter.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	q := s.Tasks.Queries.WithTx(tx)
	var status string
	var taskIssue, taskAgent pgtype.UUID
	var rawContext []byte
	err = tx.QueryRow(ctx, "SELECT status,issue_id,agent_id,COALESCE(context,'{}'::jsonb) FROM agent_task_queue WHERE id=$1 FOR UPDATE", taskID).Scan(&status, &taskIssue, &taskAgent, &rawContext)
	if err != nil {
		return ErrWakeupForbidden
	}
	var taskCtx struct {
		WakeupID            string         `json:"wakeup_id"`
		Evidence            wakeupEvidence `json:"wakeup_evidence"`
		SupplementInherited bool           `json:"wakeup_supplement_inherited"`
	}
	_ = json.Unmarshal(rawContext, &taskCtx)
	if taskIssue != issueID || util.UUIDToString(taskAgent) != agentID || (id.Valid && taskCtx.WakeupID != util.UUIDToString(id)) {
		return ErrWakeupForbidden
	}
	if status != "running" {
		return fmt.Errorf("%w: only a running run can check in", ErrWakeupConflict)
	}
	// A member is owed a reply to a comment that started this run or an earlier
	// attempt of it, or that was appended to one of them. A wakeup run's trigger
	// comment is only its delivery thread.
	var owesReply bool
	if err = tx.QueryRow(ctx, `WITH RECURSIVE attempt AS (
		SELECT id,retry_of_task_id,parent_task_id,trigger_comment_id,coalesced_comment_ids FROM agent_task_queue WHERE id=$1
		UNION
		SELECT t.id,t.retry_of_task_id,t.parent_task_id,t.trigger_comment_id,t.coalesced_comment_ids
		FROM agent_task_queue t JOIN attempt a ON t.id=COALESCE(a.retry_of_task_id,a.parent_task_id)
	)
	SELECT EXISTS(SELECT 1 FROM task_supplement s JOIN attempt a ON s.task_id=a.id)
		OR ($2::bool AND EXISTS(SELECT 1 FROM comment c JOIN attempt a ON c.id=a.trigger_comment_id OR c.id=ANY(a.coalesced_comment_ids) WHERE c.author_type='member'))`,
		taskID, taskCtx.WakeupID == "").Scan(&owesReply); err != nil {
		return err
	}
	if owesReply || taskCtx.SupplementInherited {
		return fmt.Errorf("%w: a member comment asked for this run; post a comment instead", ErrWakeupInput)
	}
	var now time.Time
	if err = tx.QueryRow(ctx, "SELECT now()").Scan(&now); err != nil {
		return err
	}
	checkin, _ := json.Marshal(map[string]any{
		"note":    note,
		"at":      now.UTC().Format(time.RFC3339),
		"task_id": util.UUIDToString(taskID),
	})
	if _, err = tx.Exec(ctx, "UPDATE agent_task_queue SET context=COALESCE(context,'{}'::jsonb)||jsonb_build_object('wakeup_checkin',$2::jsonb) WHERE id=$1", taskID, checkin); err != nil {
		return err
	}
	var activity []wakeupActivity
	if taskCtx.WakeupID != "" {
		ruleID, err := util.ParseUUID(taskCtx.WakeupID)
		if err != nil {
			return err
		}
		w, err := q.LocklessWakeup(ctx, ruleID)
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return err
		}
		if err == nil {
			details := map[string]any{"note": note, "task_id": util.UUIDToString(taskID)}
			if actorType, actorID := wakeupManualTriggerActor(taskCtx.Evidence); actorType != "" && actorID != "" {
				details["triggered_by_type"] = actorType
				details["triggered_by_id"] = actorID
			}
			row, err := recordWakeupActivity(ctx, q, w, wakeupActivityCheckin, "agent", taskAgent, details)
			if err != nil {
				return err
			}
			activity = append(activity, row)
		}
	}
	if err = tx.Commit(ctx); err != nil {
		return err
	}
	s.publishWakeupActivities(activity...)
	return nil
}

// wakeupManualTriggerActor returns the actor who clicked "Wake now" if this
// run's trigger facts include a manual trigger.
func wakeupManualTriggerActor(evidence wakeupEvidence) (string, string) {
	for i := len(evidence.Facts) - 1; i >= 0; i-- {
		if evidence.Facts[i].EventType != wakeupManualEventType {
			continue
		}
		var payload struct {
			ActorType string `json:"actor_type"`
			ActorID   string `json:"actor_id"`
		}
		if json.Unmarshal(evidence.Facts[i].Payload, &payload) == nil && payload.ActorType != "" && payload.ActorID != "" {
			return payload.ActorType, payload.ActorID
		}
	}
	return "", ""
}

// HasWakeupCheckin reports whether a completed run ended with a valid check-in
// recorded for this specific task attempt (not carried over from a retry), in
// which case its completion posts no fallback comment.
func HasWakeupCheckin(task db.AgentTaskQueue) bool {
	var ctx struct {
		Checkin *struct {
			TaskID string `json:"task_id"`
		} `json:"wakeup_checkin"`
		SupplementInherited bool `json:"wakeup_supplement_inherited"`
	}
	if json.Unmarshal(task.Context, &ctx) != nil || ctx.Checkin == nil || ctx.SupplementInherited {
		return false
	}
	return ctx.Checkin.TaskID == "" || ctx.Checkin.TaskID == util.UUIDToString(task.ID)
}
