package main

import (
	"context"
	"fmt"
	"log/slog"
	"time"

	"github.com/jackc/pgx/v5/pgtype"
	"github.com/multica-ai/multica/server/internal/capability"
	"github.com/multica-ai/multica/server/internal/inbox"
	"github.com/multica-ai/multica/server/internal/middleware"
	"github.com/multica-ai/multica/server/internal/util"
	db "github.com/multica-ai/multica/server/pkg/db/generated"
)

func notifyReadVolumeOwners(q *db.Queries) func(context.Context, middleware.ReadVolumeAlert) {
	return func(ctx context.Context, alert middleware.ReadVolumeAlert) {
		workspace, err := util.ParseUUID(alert.WorkspaceID)
		if err != nil {
			return
		}
		reader, err := util.ParseUUID(alert.UserID)
		if err != nil {
			return
		}
		ctx, cancel := context.WithTimeout(ctx, 500*time.Millisecond)
		defer cancel()
		members, err := q.ListMembers(ctx, workspace)
		if err != nil {
			slog.WarnContext(ctx, "security: lookup read-volume alert recipients failed", "workspace_id", alert.WorkspaceID, "error", err)
			return
		}
		params := db.CreateInboxItemParams{
			WorkspaceID: workspace, Type: inbox.TypeReadVolumeAlert,
			RecipientType: "member",
			Severity:      "info", Title: "Anomalous read volume",
			Body: pgtype.Text{String: fmt.Sprintf("User %s read %d bytes in this workspace in a five-minute window. Triggering credential: %s.",
				alert.UserID, alert.Bytes, alert.Credential), Valid: true},
			ActorType: pgtype.Text{String: "system", Valid: true}, ActorID: reader,
			Details:              emptyDetails,
			SecurityAlertGrants:  capability.BuiltInGrantees(capability.InboxSecurityRead, capability.Resource{Visible: true}),
			SecurityReaderGrants: capability.BuiltInGrantees(capability.WorkspaceRead, capability.Resource{Visible: true}),
		}
		for _, member := range members {
			if !capability.Can(member.Role, capability.InboxSecurityRead, capability.Resource{Visible: true}) {
				continue
			}
			params.RecipientID = member.UserID
			// Read through the inbox access checks. The general event bus also
			// relays inbox content to integrations and account-level clients.
			if _, _, err := inbox.Deliver(ctx, q, nil, inbox.Notification{Params: params}); err != nil {
				slog.WarnContext(ctx, "security: write read-volume alert failed", "workspace_id", alert.WorkspaceID, "error", err)
			}
		}
	}
}
