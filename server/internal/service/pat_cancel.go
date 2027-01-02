package service

import (
	"context"
	"errors"

	"github.com/jackc/pgx/v5/pgconn"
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

type cancellationChatKey struct{}

func withCancellationChat(ctx context.Context, chatID pgtype.UUID) context.Context {
	return context.WithValue(ctx, cancellationChatKey{}, chatID)
}

// SetPATCancellationCaller binds the authenticated caller to the transaction
// that changes run state. The database uses the binding for every update path.
func SetPATCancellationCaller(ctx context.Context, qtx *db.Queries, chatID pgtype.UUID) error {
	principal, _ := middleware.PrincipalFromContext(ctx)
	if principal.CredentialType != middleware.CredentialPAT {
		return nil
	}
	pat, _ := middleware.PersonalAccessTokenFromContext(ctx)
	tokenID, err := util.ParseUUID(pat.TokenID)
	if err != nil {
		return ErrPATCancelIdentity
	}
	return qtx.SetPATRunCancellationCaller(ctx, db.SetPATRunCancellationCallerParams{
		TokenID: tokenID, ChatID: chatID,
	})
}

func PATCancellationRefusal(err error) error {
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) {
		switch pgErr.Code {
		case "MC001":
			return ErrPATCancelChat
		case "MC002":
			return ErrPATCancelLimit
		}
	}
	if errors.Is(err, ErrPATCancelIdentity) {
		return ErrPATCancelIdentity
	}
	return nil
}
