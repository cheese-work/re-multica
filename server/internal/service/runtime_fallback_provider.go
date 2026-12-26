package service

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"

	"github.com/jackc/pgx/v5/pgtype"

	"github.com/multica-ai/multica/server/internal/inbox"
	"github.com/multica-ai/multica/server/internal/util"
	db "github.com/multica-ai/multica/server/pkg/db/generated"
	"github.com/multica-ai/multica/server/pkg/dbid"
)

// noticeExhaustedProviders tells the workspace's owners and admins once per
// outage that an agent sits on a provider that refuses work. Agents that moved
// away no longer read as exhausted, so entries from before the moves of this
// sweep are what names the outage.
func (s *TaskService) noticeExhaustedProviders(ctx context.Context, rows []fallbackEntry) {
	seen := map[string]bool{}
	for _, e := range rows {
		key := util.UUIDToString(e.WorkspaceID) + "/" + e.Provider
		if !e.Enabled || e.RuntimeID != e.CurrentRuntimeID || RuntimeFallbackBlocked(e) != RuntimeMoveExhausted || seen[key] {
			continue
		}
		seen[key] = true
		if err := s.noticeExhaustedProvider(ctx, e.WorkspaceID, e.Provider); err != nil {
			slog.Warn("runtime fallback: outage notice failed", "workspace_id", util.UUIDToString(e.WorkspaceID), "provider", e.Provider, "error", err)
		}
	}
}

func (s *TaskService) noticeExhaustedProvider(ctx context.Context, workspaceID pgtype.UUID, provider string) error {
	details, err := json.Marshal(map[string]string{"exhausted_provider": provider})
	if err != nil {
		return err
	}
	var pending inbox.Deferred
	err = s.runInTx(ctx, func(qtx *db.Queries) error {
		// Two servers sweeping at once must not both send it.
		if err := qtx.LockProviderOutageNotice(ctx, db.LockProviderOutageNoticeParams{WorkspaceID: workspaceID, Provider: provider}); err != nil {
			return err
		}
		sent, err := qtx.HasProviderOutageNotice(ctx, db.HasProviderOutageNoticeParams{WorkspaceID: workspaceID, Provider: provider})
		if err != nil || sent {
			return err
		}
		recipients, err := ListWorkspaceManagerNotificationRecipients(ctx, qtx, workspaceID)
		if err != nil {
			return err
		}
		body := fmt.Sprintf("The %s provider is out of quota or keeps rate limiting. Agents with a runtime order move to their next usable runtime. "+
			"An agent with none left waits, and a pull request waiting for its review stays unreviewed.", provider)
		for _, r := range recipients {
			if _, _, err := inbox.Deliver(ctx, qtx, &pending, inbox.Notification{Params: db.CreateInboxItemParams{
				ID: dbid.NewV7(), WorkspaceID: workspaceID, RecipientType: r.Type, RecipientID: r.ID,
				Type: "task_failed", Severity: "attention", Title: "Provider " + provider + " is not answering",
				Body:      pgtype.Text{String: body, Valid: true},
				ActorType: pgtype.Text{String: "system", Valid: true},
				Details:   details,
			}}); err != nil {
				return err
			}
		}
		return nil
	})
	if err == nil && s.Bus != nil {
		pending.Flush(s.Bus)
	}
	return err
}
