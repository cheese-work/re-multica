package handler

import (
	"bytes"
	"context"
	"crypto/hkdf"
	"crypto/sha256"
	"errors"
	"log/slog"
	"net/http"
	"os"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/multica-ai/multica/server/internal/agentsecret"
	"github.com/multica-ai/multica/server/internal/auth"
	"github.com/multica-ai/multica/server/internal/inbox"
	"github.com/multica-ai/multica/server/internal/service"
	"github.com/multica-ai/multica/server/internal/util/secretbox"
	db "github.com/multica-ai/multica/server/pkg/db/generated"
	"github.com/multica-ai/multica/server/pkg/dbid"
)

const (
	managedGitHubGrantField     agentsecret.Field = "managed_github_grant.sealed_token"
	managedGitHubGrantJWTPrefix                   = "managed-github-grant:jwt:v1:"
)

func managedGitHubGrantFallbackBox() (*secretbox.Box, error) {
	secret := os.Getenv("JWT_SECRET")
	if err := auth.ValidateJWTSecret(secret); err != nil {
		return nil, err
	}
	key, err := hkdf.Key(sha256.New, []byte(secret), nil, managedGitHubGrantJWTPrefix, secretbox.KeySize)
	if err != nil {
		return nil, err
	}
	return secretbox.New(key)
}

func (h *Handler) encryptManagedGitHubGrant(id, wsID pgtype.UUID, token []byte) ([]byte, error) {
	if h.AgentSecrets.HasKey() {
		return h.AgentSecrets.Seal(managedGitHubGrantField, wsID, token)
	}
	box, err := managedGitHubGrantFallbackBox()
	if err != nil {
		return nil, err
	}
	sealed, err := box.SealWithAAD(token, append(wsID.Bytes[:], id.Bytes[:]...))
	if err != nil {
		return nil, err
	}
	return append([]byte(managedGitHubGrantJWTPrefix), sealed...), nil
}

func (h *Handler) decryptManagedGitHubGrant(id, wsID pgtype.UUID, sealed []byte) ([]byte, error) {
	payload, serverKey := bytes.CutPrefix(sealed, []byte(managedGitHubGrantJWTPrefix))
	if !serverKey {
		return h.AgentSecrets.Open(managedGitHubGrantField, wsID, sealed)
	}
	box, err := managedGitHubGrantFallbackBox()
	if err != nil {
		return nil, err
	}
	return box.OpenWithAAD(payload, append(wsID.Bytes[:], id.Bytes[:]...))
}

func (h *Handler) reserveManagedGitHubGrant(ctx context.Context, wsID pgtype.UUID, task db.AgentTaskQueue, scope managedRepoScope, caller pgtype.UUID) (pgtype.UUID, error) {
	if !h.AgentSecrets.HasKey() {
		if _, err := managedGitHubGrantFallbackBox(); err != nil {
			return pgtype.UUID{}, err
		}
	}
	return h.Queries.ReserveManagedGitHubGrant(ctx, db.ReserveManagedGitHubGrantParams{
		WorkspaceID: wsID, ProjectID: scope.project, RuntimeID: task.RuntimeID,
		AgentID: task.AgentID, TaskID: task.ID, Principals: append(slices.Clone(scope.people), caller),
		RequiredMembers: append(slices.Clone(scope.members), caller),
	})
}

func (h *Handler) sealManagedGitHubGrant(ctx context.Context, id, wsID pgtype.UUID, grant repositoriesInstallationToken) (bool, error) {
	sealed, err := h.encryptManagedGitHubGrant(id, wsID, []byte(grant.Token))
	if err != nil {
		return false, err
	}
	return h.Queries.SealManagedGitHubGrant(ctx, db.SealManagedGitHubGrantParams{
		ID: id, SealedToken: sealed, ExpiresAt: pgtype.Timestamptz{Time: grant.ExpiresAt, Valid: true},
	})
}

func (h *Handler) dropManagedGitHubGrant(ctx context.Context, id pgtype.UUID) {
	if err := h.Queries.DeleteManagedGitHubGrant(ctx, id); err != nil {
		slog.ErrorContext(ctx, "managed GitHub grant cleanup failed", "grant_id", id, "error", err)
	}
}

func (h *Handler) refuseManagedGitHubGrant(ctx context.Context, wsID, id pgtype.UUID, grant repositoriesInstallationToken) {
	if err := h.Queries.MarkManagedGitHubGrantForRevocation(ctx, id); err != nil {
		slog.ErrorContext(ctx, "managed GitHub grant revocation could not be scheduled", "grant_id", id, "error", err)
	}
	if err := revokeGitHubInstallationToken(http.DefaultClient, grant.Token); err == nil {
		h.dropManagedGitHubGrant(ctx, id)
	} else {
		if !grant.ExpiresAt.After(time.Now()) {
			grant.ExpiresAt = time.Now().Add(time.Hour)
		}
		if _, saveErr := h.sealManagedGitHubGrant(ctx, id, wsID, grant); saveErr != nil {
			slog.ErrorContext(ctx, "managed GitHub credential could not be retained for revocation retry", "grant_id", id, "error", saveErr)
		}
		h.reportManagedGitHubRevocationFailure(ctx, wsID, id, err)
	}
}

func (h *Handler) RunManagedGitHubGrantRevocations(ctx context.Context) {
	ticker := time.NewTicker(5 * time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			h.sweepManagedGitHubGrants(ctx)
		}
	}
}

func (h *Handler) sweepManagedGitHubGrants(ctx context.Context) {
	if err := h.Queries.DeleteExpiredManagedGitHubGrants(ctx); err != nil {
		slog.ErrorContext(ctx, "managed GitHub grant expiry cleanup failed", "error", err)
	}
	for range 20 {
		queued, err := h.Queries.ClaimNextManagedGitHubGrantRevocation(ctx)
		if errors.Is(err, pgx.ErrNoRows) {
			return
		}
		if err != nil {
			slog.ErrorContext(ctx, "managed GitHub revocation queue read failed", "error", err)
			return
		}
		token, err := h.decryptManagedGitHubGrant(queued.ID, queued.WorkspaceID, queued.SealedToken)
		if err == nil {
			err = revokeGitHubInstallationToken(http.DefaultClient, string(token))
		}
		if err != nil {
			h.reportManagedGitHubRevocationFailure(ctx, queued.WorkspaceID, queued.ID, err)
			continue
		}
		h.dropManagedGitHubGrant(ctx, queued.ID)
	}
}

func (h *Handler) reportManagedGitHubRevocationFailure(ctx context.Context, wsID, grantID pgtype.UUID, err error) {
	slog.ErrorContext(ctx, "managed GitHub credential revocation failed", "grant_id", grantID, "workspace_id", wsID, "error", err)
	if err := h.deliverManagedGitHubRevocationNotice(ctx, wsID, grantID); err != nil {
		slog.ErrorContext(ctx, "managed GitHub revocation notice delivery failed", "grant_id", grantID, "workspace_id", wsID, "error", err)
	}
}

func (h *Handler) deliverManagedGitHubRevocationNotice(ctx context.Context, wsID, grantID pgtype.UUID) error {
	tx, err := h.TxStarter.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	queries := h.Queries.WithTx(tx)
	_, err = queries.ClaimManagedGitHubRevocationNotice(ctx, db.ClaimManagedGitHubRevocationNoticeParams{
		WorkspaceID: wsID, GrantID: grantID,
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	recipients, err := service.ListWorkspaceManagerNotificationRecipients(ctx, queries, wsID)
	if err != nil {
		return err
	}
	var pending inbox.Deferred
	delivered := false
	for _, recipient := range recipients {
		_, inserted, err := inbox.Deliver(ctx, queries, &pending, inbox.Notification{Params: db.CreateInboxItemParams{
			ID: dbid.NewV7(), WorkspaceID: wsID, RecipientType: recipient.Type, RecipientID: recipient.ID,
			Type: inbox.TypeManagedGitHubRevocationFailed, Severity: "attention",
			Title: "GitHub credential revocation failed",
			Body: pgtype.Text{
				String: "A Managed Bot GitHub credential may still be active. Multica retries revocation until it succeeds or the credential expires.",
				Valid:  true,
			},
			ActorType: pgtype.Text{String: "system", Valid: true},
			Details:   []byte("{}"),
		}})
		if err != nil {
			return err
		}
		delivered = delivered || inserted
	}
	if !delivered {
		return nil
	}
	if err := tx.Commit(ctx); err != nil {
		return err
	}
	pending.Flush(h.Bus)
	return nil
}
