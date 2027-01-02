package service

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/multica-ai/multica/server/internal/issuestatus"
	"github.com/multica-ai/multica/server/internal/util"
	db "github.com/multica-ai/multica/server/pkg/db/generated"
	publicapiv1 "github.com/multica-ai/multica/server/pkg/publicapi/v1"
)

const (
	commentDispatchFollowupDelay       = 24 * time.Hour
	commentDispatchFollowupLimit       = 3
	commentDispatchFollowupInstruction = "Check the linked delegation comment and record the evidence that its requested outcome is verified. For live work, verify the revision actually serving before marking delivery complete. Once you record the proof, disable this wait with multica issue wakeup disable <issue> <wakeup-id>."
)

var ErrCommentDispatchFollowupInactive = errors.New("agent handoff cannot start in backlog")

func commentDispatchFollowupID(delivery db.CommentDeliveryObligation) pgtype.UUID {
	key := fmt.Sprintf("comment-dispatch:%s:%s:%d", util.UUIDToString(delivery.CommentID), util.UUIDToString(delivery.AgentID), delivery.CommentRevision)
	return pgtype.UUID{Bytes: uuid.NewSHA1(uuid.NameSpaceOID, []byte(key)), Valid: true}
}

func isCommentDispatchFollowup(id pgtype.UUID) bool {
	// Dispatch waits use deterministic v5 IDs. Native member and system
	// wakeups use v7, as in RetireCommentDispatchFollowups.
	return id.Valid && uuid.UUID(id.Bytes).Version() == 5
}

func lockCommentDispatchFollowupClaim(ctx context.Context, q *db.Queries, delivery db.CommentDeliveryObligation) error {
	_, err := q.LockClaimedCommentDeliveryObligation(ctx, db.LockClaimedCommentDeliveryObligationParams{
		WorkspaceID: delivery.WorkspaceID, CommentID: delivery.CommentID, AgentID: delivery.AgentID,
		CommentRevision: delivery.CommentRevision, LeaseUntil: delivery.LeaseUntil,
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return ErrCommentDeliveryChanged
	}
	return err
}

func rearmCommentDispatchFollowup(ctx context.Context, tx pgx.Tx, id pgtype.UUID) error {
	_, err := tx.Exec(ctx, `UPDATE issue_wakeup SET enabled=true, next_fire_at=now()+$2::bigint*interval '1 second',
		expires_at=NULL, timed_out_at=NULL, last_task_id=NULL, last_error=NULL,
		instruction=$3, revision=revision+1, updated_at=now() WHERE id=$1`,
		id, int64(commentDispatchFollowupDelay.Seconds()), commentDispatchFollowupInstruction)
	return err
}

// recoverCommentDispatchFollowup is the dispatch-specific branch of finished
// issue recovery. Acceptance or closure stops the wait through the normal
// issue lifecycle. A terminal check alone carries no outcome evidence.
func (s *IssueWakeupService) recoverCommentDispatchFollowup(ctx context.Context, task db.AgentTaskQueue) error {
	tx, err := s.Tasks.TxStarter.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	q := s.Tasks.Queries.WithTx(tx)
	issue, err := q.LockWakeupIssue(ctx, task.IssueID)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	active, err := IssueAllowsWakeups(ctx, q, issue)
	if err != nil || !active || issue.Status == issuestatus.Backlog {
		return err
	}
	w, err := q.LockIssueWakeup(ctx, task.TriggerEvidenceRefID)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	if w.IssueID != issue.ID || w.WorkspaceID != issue.WorkspaceID || w.AgentID != task.AgentID ||
		w.LastTaskID != task.ID || w.Enabled || w.DisabledAt.Valid || w.PausedReason.Valid {
		return nil
	}
	if err := settleCommentDispatchCheck(ctx, tx, q, w, task); err != nil {
		return err
	}
	return s.commitDispatch(ctx, tx, q, w, nil)
}

func humanCancelledDispatchCheck(task db.AgentTaskQueue) bool {
	return task.Status == "cancelled" && task.CancelledByType.String == string(publicapiv1.ActorMember)
}

func settleCommentDispatchCheck(ctx context.Context, tx pgx.Tx, q *db.Queries, w db.IssueWakeup, task db.AgentTaskQueue) error {
	if humanCancelledDispatchCheck(task) {
		_, err := tx.Exec(ctx, `UPDATE issue_wakeup SET enabled=false, disabled_at=now(),
			next_fire_at=NULL, updated_at=now() WHERE id=$1`, w.ID)
		return err
	}
	if w.FireCount >= commentDispatchFollowupLimit {
		return q.PauseIssueWakeup(ctx, db.PauseIssueWakeupParams{
			ID: w.ID, PausedReason: pgtype.Text{String: wakeupPausedMaxFires, Valid: true},
		})
	}
	return rearmCommentDispatchFollowup(ctx, tx, w.ID)
}

// DisarmRefusedCommentDispatch withdraws the provisional wait after enqueue
// fails. A retry can arm it again, while a stale attempt cannot withdraw the
// current delivery's wait.
func (s *IssueWakeupService) DisarmRefusedCommentDispatch(ctx context.Context, delivery db.CommentDeliveryObligation) error {
	tx, err := s.Tasks.TxStarter.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	q := s.Tasks.Queries.WithTx(tx)
	if _, err := q.LockWakeupIssue(ctx, delivery.IssueID); err != nil {
		return err
	}
	if err := lockCommentDispatchFollowupClaim(ctx, q, delivery); err != nil {
		return err
	}
	id := commentDispatchFollowupID(delivery)
	w, err := q.LockIssueWakeup(ctx, id)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	if w.WorkspaceID != delivery.WorkspaceID || w.IssueID != delivery.IssueID {
		return ErrWakeupConflict
	}
	if w.FireCount != 0 || w.LastTaskID.Valid || !w.Enabled {
		return nil
	}
	if err := q.DeleteIssueWakeupReceipts(ctx, id); err != nil {
		return err
	}
	if err := q.DeleteIssueWakeup(ctx, db.DeleteIssueWakeupParams{ID: id, IssueID: w.IssueID}); err != nil {
		return err
	}
	activity, err := recordWakeupActivity(ctx, q, w, wakeupActivityDeleted, "system", pgtype.UUID{}, nil)
	if err != nil {
		return err
	}
	if err := tx.Commit(ctx); err != nil {
		return err
	}
	s.publishWakeupActivities(activity)
	return nil
}
