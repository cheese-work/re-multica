package handler

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/multica-ai/multica/server/internal/service"
	db "github.com/multica-ai/multica/server/pkg/db/generated"
	"github.com/multica-ai/multica/server/pkg/dbid"
	"github.com/multica-ai/multica/server/pkg/featureflag"
)

const codeVerificationRunLimit = 10

func (h *Handler) requestCodeVerification(ctx context.Context, c db.Comment, block commentCodeBlock, actor pgtype.UUID) error {
	if !actor.Valid {
		return nil
	}
	tx, err := h.TxStarter.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	current, err := h.Queries.WithTx(tx).LockLiveComment(ctx, db.LockLiveCommentParams{ID: c.ID, WorkspaceID: c.WorkspaceID})
	if err != nil {
		return err
	}
	if current.Revision != c.Revision {
		return pgx.ErrNoRows
	}
	_, err = tx.Exec(ctx, `INSERT INTO comment_code_verification
		(comment_id, sha256, language, host, run_user, author_lab, requested_at, requested_revision, requester_id)
		VALUES ($1,$2,$3,$4,$5,'',clock_timestamp(),$6,$7)
		ON CONFLICT (comment_id,sha256,language,host,run_user) DO UPDATE
		SET requested_at=excluded.requested_at, requested_revision=excluded.requested_revision, requester_id=excluded.requester_id
		WHERE comment_code_verification.verdict IS NULL
		AND comment_code_verification.requested_revision IS DISTINCT FROM excluded.requested_revision
		AND NOT EXISTS (SELECT 1 FROM agent_task_queue t WHERE t.id=comment_code_verification.task_id
			AND t.status NOT IN ('completed','failed','cancelled'))`,
		c.ID, block.SHA256, block.Language, block.Host, block.User, c.Revision, actor)
	if err != nil {
		return err
	}
	if err := tx.Commit(ctx); err != nil {
		return err
	}
	if _, err := h.admitCodeVerification(ctx, c.WorkspaceID); err != nil {
		slog.Warn("shell verification admission deferred", "workspace_id", c.WorkspaceID, "error", err)
	}
	return nil
}

// AdmitWaitingCodeVerifications drains persisted requests after capacity returns.
// Each transaction consumes at most one request, and the next tick can resume it.
func (h *Handler) AdmitWaitingCodeVerifications(ctx context.Context) (int, error) {
	rows, err := h.DB.Query(ctx, `SELECT DISTINCT c.workspace_id
		FROM comment_code_verification v JOIN comment c ON c.id=v.comment_id
		WHERE v.requested_at IS NOT NULL`)
	if err != nil {
		return 0, err
	}
	workspaces, err := pgx.CollectRows(rows, pgx.RowTo[pgtype.UUID])
	if err != nil {
		return 0, err
	}
	var processed int
	var sweepErr error
	for _, workspace := range workspaces {
		for range codeVerificationRunLimit {
			progress, err := h.admitCodeVerification(ctx, workspace)
			if err != nil {
				sweepErr = errors.Join(sweepErr, err)
			}
			if !progress || err != nil {
				break
			}
			processed++
		}
	}
	return processed, sweepErr
}

func (h *Handler) admitCodeVerification(ctx context.Context, workspace pgtype.UUID) (bool, error) {
	tx, err := h.TxStarter.Begin(ctx)
	if err != nil {
		return false, err
	}
	defer tx.Rollback(ctx)
	// Admission has its own transaction lock. Enqueue still takes the normal
	// agent -> workspace -> issue/runtime row locks.
	if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtextextended('comment-code-verification:' || $1::uuid::text, 0))`, workspace); err != nil {
		return false, err
	}
	// Reserve a slot for every run that can still start. An older run which
	// starts later retains its slot for an hour from that start.
	var used int
	if err := tx.QueryRow(ctx, `SELECT count(*) FROM agent_task_queue
		WHERE context->>'code_verification'='true' AND context->>'workspace_id'=$1
		AND (GREATEST(created_at, started_at) > clock_timestamp() - interval '1 hour'
			OR (started_at IS NULL AND status NOT IN ('completed','failed','cancelled')))`,
		uuidToString(workspace)).Scan(&used); err != nil || used >= codeVerificationRunLimit {
		return false, err
	}
	var commentID, actor pgtype.UUID
	var key codeBlockKey
	var revision int64
	err = tx.QueryRow(ctx, `SELECT v.comment_id, v.sha256, v.language, v.host, v.run_user, v.requested_revision, v.requester_id
		FROM comment_code_verification v JOIN comment c ON c.id=v.comment_id
		WHERE c.workspace_id=$1 AND v.requested_at IS NOT NULL
		ORDER BY v.requested_at, v.comment_id, v.sha256, v.language, v.host, v.run_user LIMIT 1`, workspace).
		Scan(&commentID, &key.SHA256, &key.Language, &key.Host, &key.User, &revision, &actor)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	ctx = featureflag.WithEvalContext(ctx, featureflag.EvalContext{
		WorkspaceID: uuidToString(workspace), UserID: uuidToString(actor),
	})
	if !h.codeVerificationEnabled(ctx) {
		return false, nil
	}
	qtx := h.Queries.WithTx(tx)
	c, err := qtx.GetCommentInWorkspace(ctx, db.GetCommentInWorkspaceParams{ID: commentID, WorkspaceID: workspace})
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return false, err
	}
	var reviewer db.Agent
	var authorLab string
	if err == nil && !c.DeletedAt.Valid && c.Revision == revision {
		reviewer, authorLab = codeReviewer(ctx, qtx, c, actor)
	}
	var task db.AgentTaskQueue
	if reviewer.ID.Valid {
		task, err = enqueueCodeVerification(ctx, tx, qtx, workspace, commentID, actor, revision, reviewer, authorLab)
		if err != nil {
			return false, err
		}
	}
	tag, err := tx.Exec(ctx, `UPDATE comment_code_verification
		SET requested_at=NULL, requested_revision=NULL, requester_id=NULL,
			task_id=COALESCE($1, task_id), author_lab=CASE WHEN $1::uuid IS NULL THEN author_lab ELSE $2 END
		WHERE comment_id=$3 AND sha256=$4 AND language=$5 AND host=$6 AND run_user=$7 AND requested_revision=$8`,
		task.ID, authorLab, commentID, key.SHA256, key.Language, key.Host, key.User, revision)
	if err != nil {
		return false, err
	}
	if tag.RowsAffected() == 0 {
		return true, nil // A newer request replaced this one. Roll back any enqueue.
	}
	if err := tx.Commit(ctx); err != nil {
		return false, err
	}
	if task.ID.Valid {
		h.TaskService.NotifyTaskEnqueued(ctx, task)
	}
	return true, nil
}

func enqueueCodeVerification(ctx context.Context, tx pgx.Tx, q *db.Queries, workspace, commentID, actor pgtype.UUID, revision int64, reviewer db.Agent, authorLab string) (db.AgentTaskQueue, error) {
	var empty db.AgentTaskQueue
	// Lock the selected agent before the workspace and the source issue.
	var id pgtype.UUID
	if err := tx.QueryRow(ctx, `SELECT id FROM agent WHERE id=$1 FOR NO KEY UPDATE`, reviewer.ID).Scan(&id); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return empty, nil
		}
		return empty, err
	}
	if err := tx.QueryRow(ctx, `SELECT id FROM workspace WHERE id=$1 FOR KEY SHARE`, workspace).Scan(&id); err != nil {
		return empty, err
	}
	c, err := q.LockLiveComment(ctx, db.LockLiveCommentParams{ID: commentID, WorkspaceID: workspace})
	if errors.Is(err, pgx.ErrNoRows) || (err == nil && c.Revision != revision) {
		return empty, nil
	}
	if err != nil {
		return empty, err
	}
	// The comment lock also fences a project move. Re-read the reviewer's
	// runtime and permissions after taking it.
	current, err := q.GetAgentInWorkspace(ctx, db.GetAgentInWorkspaceParams{ID: reviewer.ID, WorkspaceID: workspace})
	if err != nil {
		return empty, err
	}
	runtime, err := q.GetAgentRuntimeForWorkspace(ctx, db.GetAgentRuntimeForWorkspaceParams{ID: current.RuntimeID, WorkspaceID: workspace})
	if errors.Is(err, pgx.ErrNoRows) || current.RuntimeID != reviewer.RuntimeID {
		return empty, nil
	}
	if err != nil {
		return empty, err
	}
	if current.ArchivedAt.Valid || !codeReviewerRuntimeEligible(runtime, authorLab) ||
		!codeReviewAccess(ctx, q, c, current, actor, runtime.OwnerID) {
		return empty, nil
	}
	payload, _ := json.Marshal(service.QuickCreateContext{
		Type: service.QuickCreateContextType, WorkspaceID: uuidToString(workspace), RequesterID: uuidToString(actor),
		CodeVerification: true, CodeVerificationCommentID: uuidToString(c.ID),
	})
	task, err := q.CreateQuickCreateTask(ctx, db.CreateQuickCreateTaskParams{
		ID: dbid.NewV7(), AgentID: current.ID, RuntimeID: current.RuntimeID, Context: payload,
		OriginatorUserID: actor, AccountableUserID: actor,
		OriginatorSource: pgtype.Text{String: "comment_source", Valid: true},
	})
	if err != nil {
		return empty, err
	}
	_, err = tx.Exec(ctx, `UPDATE agent_task_queue SET force_fresh_session=true, max_attempts=1 WHERE id=$1`, task.ID)
	return task, err
}
