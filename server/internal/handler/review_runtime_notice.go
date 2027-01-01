package handler

import (
	"context"
	"errors"
	"fmt"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	db "github.com/multica-ai/multica/server/pkg/db/generated"
)

// noticeReviewWithoutRuntime tells the author and the workspace owner once per
// head that a queued review has had no eligible runtime for reviewCIWait. Each
// part is idempotent, so a failed or concurrent sweep can repeat it safely.
func (h *Handler) noticeReviewWithoutRuntime(ctx context.Context, issue db.Issue, task db.AgentTaskQueue) error {
	head, err := h.Queries.GetIssueReviewHeadSha(ctx, issue.ID)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return err
	}
	subject := "commit " + head
	if head == "" {
		subject = "review run " + uuidToString(task.ID) // an OpsReview needs no pull request
	}
	// The wait starts when this head is first seen without a runtime, so a
	// push during the wait does not cause an immediate second notice.
	var due bool
	if err := h.DB.QueryRow(ctx, `WITH wait AS (
			UPDATE agent_task_queue SET context=COALESCE(context,'{}'::jsonb) || jsonb_build_object('review_runtime_wait',
				CASE WHEN context->'review_runtime_wait'->>'subject'=$2 THEN context->'review_runtime_wait'
				ELSE jsonb_build_object('subject',$2::text,'since',now()) END)
			WHERE id=$1 AND status='queued' AND started_at IS NULL
			RETURNING context->'review_runtime_wait' AS state)
		SELECT (state->>'since')::timestamptz <= now()-make_interval(secs => $3::double precision)
			AND NOT state ? 'notified' FROM wait`, task.ID, subject, reviewCIWait.Seconds()).Scan(&due); err != nil || !due {
		return err
	}
	note := fmt.Sprintf("Review has waited 30 minutes because no runtime is eligible to review %s. "+
		"Either the lab that wrote a commit is unknown, both labs wrote commits and this change does not qualify for a same-lab clean session, or no runtime of an independent lab is available. "+
		"Check the commit authors and the reviewer's runtime order. The review stays queued and starts when a runtime is eligible; do not push only to retry it.", subject)
	var returned bool
	if err := h.DB.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM agent_task_queue WHERE issue_id=$1 AND handoff_note=$2)`,
		issue.ID, note).Scan(&returned); err != nil {
		return err
	}
	if !returned {
		h.returnReviewToAuthor(ctx, issue, note, task) // best effort: a PR may have no agent author
	}
	key := "review runtime\n" + subject
	id := pgtype.UUID{Bytes: uuid.NewSHA1(issue.ID.Bytes, []byte(key)), Valid: true}
	if err := errors.Join(h.noteIssueNotice(ctx, issue, note, pgtype.UUID{}, id),
		h.TaskService.NoticeReviewWithoutRuntime(ctx, issue, subject, note)); err != nil {
		return err
	}
	_, err = h.DB.Exec(ctx, `UPDATE agent_task_queue SET context=jsonb_set(context,'{review_runtime_wait,notified}','true')
		WHERE id=$1 AND context->'review_runtime_wait'->>'subject'=$2`, task.ID, subject)
	return err
}
