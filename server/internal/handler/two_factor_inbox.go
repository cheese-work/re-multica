package handler

import (
	"context"
	"fmt"
	"log/slog"
	"net/url"
	"time"

	"github.com/jackc/pgx/v5/pgtype"
	"github.com/multica-ai/multica/server/internal/capability"
	"github.com/multica-ai/multica/server/internal/service"
	db "github.com/multica-ai/multica/server/pkg/db/generated"
	"github.com/multica-ai/multica/server/pkg/protocol"
)

var twoFactorInboxTitles = map[service.TwoFactorEvent]string{
	service.TwoFactorEnabled:              "Two-step verification turned on",
	service.TwoFactorDisabled:             "Two-step verification turned off",
	service.TwoFactorRecoveryCodesRenewed: "Recovery codes replaced",
	service.TwoFactorRecoveryCodeUsed:     "Recovery code used",
	service.TwoFactorPasskeyAdded:         "Passkey added",
	service.TwoFactorPasskeyRemoved:       "Passkey removed",
	service.TwoFactorAuthenticatorAdded:   "Authenticator app added",
	service.TwoFactorAuthenticatorRemoved: "Authenticator app removed",
	service.TwoFactorRunsDisabled:         "Two-step verification for runs turned off",
}

func (h *Handler) notifyTwoFactorInbox(ctx context.Context, userID pgtype.UUID, event service.TwoFactorEvent, remaining int, at time.Time) {
	title := twoFactorInboxTitles[event]
	if title == "" {
		slog.Error("account security event has no inbox text", "event", event)
		return
	}
	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	if event != service.TwoFactorRecoveryCodeUsed && event != service.TwoFactorDisabled {
		count, err := h.Queries.CountUnusedUserRecoveryCodes(ctx, userID)
		remaining = -1
		if err == nil {
			remaining = int(count)
		}
	}
	body := "When: " + at.UTC().Format("2006-01-02 15:04:05 UTC") + "."
	if remaining >= 0 {
		body += fmt.Sprintf(" Recovery codes remaining: %d.", remaining)
	}
	body += "\nIf this wasn’t you, sign out other devices and generate new recovery codes. If two-step verification was turned off, turn it back on first."
	h.writeAccountSecurityInbox(ctx, userID, title, body, "")
}

func (h *Handler) passkeyReplacementHost(ctx context.Context, userID pgtype.UUID, hasUsablePasskey bool) string {
	if h.Passkeys == nil || hasUsablePasskey {
		return ""
	}
	rpID := h.Passkeys.Config.RPID
	older, err := h.Queries.HasPasskeysForAnotherRP(ctx, db.HasPasskeysForAnotherRPParams{UserID: userID, RpID: rpID})
	if err != nil {
		slog.Warn("failed to look up passkeys registered for another address", "error", err)
	}
	if !older {
		return ""
	}
	// The relying party lists the canonical app first when eligible, then
	// trusted HTTPS origins. The raw app URL may be an IP or outside the RP.
	if len(h.Passkeys.Config.RPOrigins) > 0 {
		if app, err := url.Parse(h.Passkeys.Config.RPOrigins[0]); err == nil {
			return app.Host
		}
	}
	return ""
}

func (h *Handler) notifyPasskeyAddress(ctx context.Context, userID pgtype.UUID, host string) {
	if host == "" {
		return
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 3*time.Second)
	defer cancel()
	h.writeAccountSecurityInbox(ctx, userID, "Passkeys registered for another address",
		fmt.Sprintf("Passkeys registered for another address cannot be used here. Add a passkey in security settings on %s.", host), host)
}

func (h *Handler) writeAccountSecurityInbox(ctx context.Context, userID pgtype.UUID, title, body, address string) {
	workspaceID, err := h.Queries.CreateAccountSecurityInboxItem(ctx, db.CreateAccountSecurityInboxItemParams{
		WorkspaceGrants: accountSecurityWorkspaceGrants(), UserID: userID, Title: title, Body: pgtype.Text{String: body, Valid: true}, Address: address,
	})
	if err != nil {
		if !isNotFound(err) {
			slog.Warn("failed to write account security inbox item", "error", err)
		}
		return
	}
	// Request a refetch through the session-only read gate without broadcasting the item.
	if workspaceID.Bytes != ([16]byte{}) && h.Bus != nil {
		h.publish(protocol.EventInboxBatchRead, uuidToString(workspaceID), "system", "", map[string]any{
			"recipient_id": uuidToString(userID), "count": 0,
		})
	}
}

// Guest access excludes the workspace Inbox. Queue the notice until the
// account has full access to one of its workspaces.
func accountSecurityWorkspaceGrants() []string {
	return capability.BuiltInGrantees(capability.WorkspaceReadFull, capability.Resource{Visible: true, Listed: true})
}
