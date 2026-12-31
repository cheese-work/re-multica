package service

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"time"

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

func (s *TaskService) noticeRuntimeManagers(ctx context.Context, workspaceID, issueID pgtype.UUID, kind, detail, key, title, body string) error {
	details, _ := json.Marshal(map[string]string{detail: key})
	var pending inbox.Deferred
	err := s.runInTx(ctx, func(qtx *db.Queries) error {
		// Two servers sweeping at once must not both send it.
		if err := qtx.LockProviderOutageNotice(ctx, db.LockProviderOutageNoticeParams{WorkspaceID: workspaceID, Provider: key}); err != nil {
			return err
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

// Keep the notification workspace-scoped. The claim may belong to a private
// issue, so do not attach it or expose the task identifier in its visible text.
func (s *TaskService) noticeRepeatedClaimRequeue(ctx context.Context, task db.AgentTaskQueue, reason string) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 2*time.Second)
	defer cancel()
	agent, err := s.Queries.GetAgent(ctx, task.AgentID)
	if err == nil {
		err = s.noticeRuntimeManagers(ctx, agent.WorkspaceID, pgtype.UUID{}, "task_failed",
			"claim_requeue", util.UUIDToString(task.ID)+"/"+reason,
			"An agent run keeps returning to the queue",
			fmt.Sprintf("A run was requeued more than ten times for %s. Check the agent queue and runtime logs.", reason))
	}
	if err != nil {
		slog.Warn("claim requeue Inbox notice failed", "task_id", util.UUIDToString(task.ID), "err", err)
	}
}
