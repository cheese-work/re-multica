package service

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5/pgtype"

	"github.com/multica-ai/multica/server/internal/middleware"
	"github.com/multica-ai/multica/server/internal/util"
	db "github.com/multica-ai/multica/server/pkg/db/generated"
)

var (
	ErrPATCancelLimit    = errors.New("personal access token limit: 3 run cancellations per 10 minutes")
	ErrPATCancelChat     = errors.New("personal access token cancellation requires the matching chat_session_id for a chat run")
	ErrPATCancelIdentity = errors.New("personal access token identity is required to cancel runs")
)

// RecordPATRunCancellations runs inside the same transaction as the state
// changes. The token row serializes concurrent cancellations across replicas
// and workspaces. A refusal rolls back the proposed cancellations together.
func RecordPATRunCancellations(ctx context.Context, q *db.Queries, chatID pgtype.UUID, tasks ...db.AgentTaskQueue) error {
	principal, _ := middleware.PrincipalFromContext(ctx)
	if principal.CredentialType != middleware.CredentialPAT || len(tasks) == 0 {
		return nil
	}
	for _, task := range tasks {
		if task.ChatSessionID.Valid && task.ChatSessionID != chatID {
			return ErrPATCancelChat
		}
	}
	if len(tasks) > 3 {
		return ErrPATCancelLimit
	}
	pat, _ := middleware.PersonalAccessTokenFromContext(ctx)
	tokenID, err := util.ParseUUID(pat.TokenID)
	if err != nil {
		return ErrPATCancelIdentity
	}
	n, err := q.RecordPATRunCancellations(ctx, db.RecordPATRunCancellationsParams{
		TokenID: tokenID, CancelCount: int32(len(tasks)),
	})
	if err != nil {
		return fmt.Errorf("record PAT run cancellations: %w", err)
	}
	if n == 0 {
		return ErrPATCancelLimit
	}
	return nil
}
