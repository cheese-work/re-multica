package main

import (
	"context"
	"fmt"
	"log/slog"
	"slices"
	"time"

	"github.com/jackc/pgx/v5/pgtype"
	"github.com/multica-ai/multica/server/internal/capability"
	"github.com/multica-ai/multica/server/internal/events"
	"github.com/multica-ai/multica/server/internal/inbox"
	"github.com/multica-ai/multica/server/internal/middleware"
	"github.com/multica-ai/multica/server/internal/util"
	db "github.com/multica-ai/multica/server/pkg/db/generated"
	"github.com/multica-ai/multica/server/pkg/protocol"
)

func notifyReadVolumeOwners(q *db.Queries, bus *events.Bus) func(context.Context, middleware.ReadVolumeAlert) {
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
		members, err := q.ListMembersWithUser(ctx, workspace)
		if err != nil {
			slog.WarnContext(ctx, "security: lookup read-volume alert recipients failed", "workspace_id", alert.WorkspaceID, "error", err)
			return
		}
		readerIndex := slices.IndexFunc(members, func(member db.ListMembersWithUserRow) bool {
			return member.UserID == reader
		})
		if readerIndex < 0 {
			return
		}
		identity := members[readerIndex]
		details := emptyDetails
		if alert.Reads > 0 {
			details = (inbox.ReadVolumeReport{
				ReadVolumeAlert: alert, ReaderName: identity.UserName, ReaderEmail: identity.UserEmail,
			}).Details()
		}
		params := db.CreateInboxItemParams{
			WorkspaceID: workspace, Type: inbox.TypeReadVolumeAlert,
			RecipientType: "member",
			Severity:      "info", Title: "Anomalous read volume",
			Body: pgtype.Text{String: fmt.Sprintf("%s (%s) read %d bytes in this workspace in a five-minute window. Triggering credential: %s.",
				identity.UserName, identity.UserEmail, alert.Bytes, alert.Credential), Valid: true},
			ActorType: pgtype.Text{String: "system", Valid: true}, ActorID: reader,
			Details:              details,
			SecurityAlertGrants:  capability.BuiltInGrantees(capability.InboxSecurityRead, capability.Resource{Visible: true}),
			SecurityReaderGrants: capability.BuiltInGrantees(capability.WorkspaceRead, capability.Resource{Visible: true}),
		}
		for _, member := range members {
			if !capability.Can(member.Role, capability.InboxSecurityRead, capability.Resource{Visible: true}) {
				continue
			}
			params.RecipientID = member.UserID
			_, inserted, err := inbox.Deliver(ctx, q, nil, inbox.Notification{Params: params})
			if err != nil {
				slog.WarnContext(ctx, "security: write read-volume alert failed", "workspace_id", alert.WorkspaceID, "error", err)
			}
			if inserted && bus != nil {
				// An empty batch-read tells clients to refetch through the inbox access checks.
				bus.Publish(events.Event{
					Type: protocol.EventInboxBatchRead, WorkspaceID: alert.WorkspaceID, ActorType: "system",
					Payload: map[string]any{"recipient_id": util.UUIDToString(member.UserID), "count": 0},
				})
			}
		}
	}
}
