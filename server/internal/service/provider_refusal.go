package service

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/multica-ai/multica/server/internal/capability"
	"github.com/multica-ai/multica/server/internal/inbox"
	db "github.com/multica-ai/multica/server/pkg/db/generated"
	"github.com/multica-ai/multica/server/pkg/dbid"
)

func checkIssueProviderRefusal(ctx context.Context, q *db.Queries, issueID pgtype.UUID) error {
	_, err := q.GetIssueProviderRefusal(ctx, issueID)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		return nil
	case err != nil:
		return fmt.Errorf("read provider safety hold: %w", err)
	default:
		return ErrProviderPolicyReplay
	}
}

// recordProviderRefusal runs in the terminal transition transaction, so a
// duplicate report cannot advance the hold or count the same run twice.
func recordProviderRefusal(ctx context.Context, q *db.Queries, task db.AgentTaskQueue, pending *inbox.Deferred) error {
	if task.IssueID.Valid {
		if err := q.SetIssueProviderRefusal(ctx, db.SetIssueProviderRefusalParams{IssueID: task.IssueID, TaskID: task.ID}); err != nil {
			return err
		}
	}
	agent, err := q.GetAgent(ctx, task.AgentID)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	ws, err := q.GetWorkspace(ctx, agent.WorkspaceID)
	if err != nil {
		return err
	}
	threshold := 3
	if policy, err := ParseDispatchPolicy(ws.Settings); err == nil && policy != nil && policy.ProviderRefusalAlertCount != nil {
		threshold = *policy.ProviderRefusalAlertCount
	}
	if err := q.LockProviderOutageNotice(ctx, db.LockProviderOutageNoticeParams{WorkspaceID: ws.ID, Provider: "safety-refusals"}); err != nil {
		return err
	}
	count, err := q.RecentProviderRefusalCount(ctx, ws.ID)
	if err != nil || int(count) < threshold {
		return err
	}
	sent, err := q.HasRecentProviderRefusalNotice(ctx, ws.ID)
	if err != nil || sent {
		return err
	}
	members, err := q.ListMembers(ctx, ws.ID)
	if err != nil {
		return err
	}
	for _, recipient := range members {
		if !capability.Can(recipient.Role, capability.InboxSecurityRead, capability.Resource{Visible: true}) {
			continue
		}
		_, _, err := inbox.Deliver(ctx, q, pending, inbox.Notification{IgnorePreferences: true, Params: db.CreateInboxItemParams{
			ID: dbid.NewV7(), WorkspaceID: ws.ID, RecipientID: recipient.UserID,
			RecipientType: "member",
			Type:          "task_failed", Severity: "attention", Title: "Provider safety refusals",
			Body:      pgtype.Text{String: fmt.Sprintf("Providers refused %d runs in this workspace in the last 24 hours.", count), Valid: true},
			ActorType: pgtype.Text{String: "system", Valid: true}, Details: []byte(`{"provider_safety_refusal":true}`),
		}})
		if err != nil {
			return err
		}
	}
	return nil
}
