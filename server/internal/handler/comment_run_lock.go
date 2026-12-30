package handler

import (
	"context"
	"errors"
	"log/slog"
	"net/http"

	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgtype"

	db "github.com/multica-ai/multica/server/pkg/db/generated"
)

var errCommentRunLocked = errors.New("This comment belongs to a finished run. Post a new reply to make a correction.")

// The caller must own the issue lock and keep the transaction open through
// the mutation. A busy run is retryable and must never become an allowed write.
func guardCommentRunMutation(ctx context.Context, q *db.Queries, commentID, workspaceID pgtype.UUID) error {
	enabled, err := q.WorkspaceFinishedRunCommentLock(ctx, workspaceID)
	if err != nil || !enabled {
		return err
	}
	if err := q.LockRunsForCommentMutation(ctx, db.LockRunsForCommentMutationParams{
		CommentID: commentID, WorkspaceID: workspaceID,
	}); err != nil {
		return err
	}
	locked, err := q.ListCommentsLockedByFinishedRun(ctx, db.ListCommentsLockedByFinishedRunParams{
		CommentIds: []pgtype.UUID{commentID}, WorkspaceID: workspaceID,
	})
	if len(locked) != 0 {
		return errCommentRunLocked
	}
	return err
}

func WriteCommentRunLockError(w http.ResponseWriter, err error) bool {
	if errors.Is(err, errCommentRunLocked) {
		writeErrorCode(w, http.StatusConflict, "comment_run_locked", errCommentRunLocked.Error())
		return true
	}
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) && pgErr.Code == "55P03" {
		writeErrorCode(w, http.StatusConflict, "comment_run_busy", "A run is changing state. Try this change again.")
		return true
	}
	return false
}

func (h *Handler) lockedRunComments(ctx context.Context, workspaceID pgtype.UUID, ids []pgtype.UUID) map[pgtype.UUID]bool {
	if len(ids) == 0 {
		return nil
	}
	rows, err := h.Queries.ListCommentsLockedByFinishedRun(ctx, db.ListCommentsLockedByFinishedRunParams{
		CommentIds: ids, WorkspaceID: workspaceID,
	})
	if err != nil {
		slog.Warn("load finished run comment locks", "error", err)
		return nil
	}
	locked := make(map[pgtype.UUID]bool, len(rows))
	for _, id := range rows {
		locked[id] = true
	}
	return locked
}
