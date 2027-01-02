package service

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"

	"github.com/jackc/pgx/v5"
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
	body := fmt.Sprintf("The %s provider is out of quota or keeps rate limiting. Agents with a runtime order move to their next usable runtime. "+
		"An agent with none left waits, and a pull request waiting for its review stays unreviewed.", provider)
	return s.noticeRuntimeManagers(ctx, workspaceID, pgtype.UUID{}, "task_failed", "exhausted_provider", provider, "Provider "+provider+" is not answering", body)
}

// noticeRuntimeManagers sends nothing when a mark is already set. Marks commit
// together with the inbox rows.
func (s *TaskService) noticeRuntimeManagers(ctx context.Context, workspaceID, issueID pgtype.UUID, kind, detail, key, title, body string, marks ...func(pgx.Tx) (bool, error)) error {
	details, _ := json.Marshal(map[string]string{detail: key})
	var pending inbox.Deferred
	err := s.runInTxHandle(ctx, func(tx pgx.Tx, qtx *db.Queries) error {
		// Two servers sweeping at once must not both send it.
		if err := qtx.LockProviderOutageNotice(ctx, db.LockProviderOutageNoticeParams{WorkspaceID: workspaceID, Provider: key}); err != nil {
			return err
		}
		for _, mark := range marks {
			if set, err := mark(tx); err != nil || !set {
				return err
			}
		}
		sent, err := qtx.HasRuntimeManagerNotice(ctx, db.HasRuntimeManagerNoticeParams{WorkspaceID: workspaceID, Details: details})
		if err != nil || sent {
			return err
		}
		recipients, err := ListWorkspaceManagerNotificationRecipients(ctx, qtx, workspaceID)
		if err != nil {
			return err
		}
		for _, r := range recipients {
			if _, _, err := inbox.Deliver(ctx, qtx, &pending, inbox.Notification{Params: db.CreateInboxItemParams{
				ID: dbid.NewV7(), WorkspaceID: workspaceID, RecipientType: r.Type, RecipientID: r.ID,
				IssueID: issueID, Type: kind, Severity: "attention", Title: title,
				Body:      pgtype.Text{String: body, Valid: true},
				ActorType: pgtype.Text{String: "system", Valid: true},
				Details:   details,
			}}); err != nil {
				return err
			}
		}
		return nil
	})
	if err == nil {
		pending.Flush(s.Bus)
	}
	return err
}
