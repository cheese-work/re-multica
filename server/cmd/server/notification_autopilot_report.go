package main

import (
	"context"
	"encoding/json"
	"log/slog"

	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/multica-ai/multica/server/internal/events"
	"github.com/multica-ai/multica/server/internal/inbox"
	"github.com/multica-ai/multica/server/internal/util"
	db "github.com/multica-ai/multica/server/pkg/db/generated"
)

func settleCompletedAutopilotReport(ctx context.Context, pool *pgxpool.Pool, q *db.Queries, bus *events.Bus, e events.Event) {
	payload, _ := e.Payload.(map[string]any)
	status, _ := payload["status"].(string)
	runID, _ := payload["run_id"].(string)
	run, workspace := optionalUUID(runID), optionalUUID(e.WorkspaceID)
	if status != "completed" || !run.Valid || !workspace.Valid {
		return
	}
	issues, err := q.ListPendingIssuesForScheduledAutopilotRun(ctx, db.ListPendingIssuesForScheduledAutopilotRunParams{
		RunID: run, WorkspaceID: workspace,
	})
	if err != nil {
		slog.Warn("autopilot report: list pending issues", "run_id", runID, "error", err)
		return
	}
	for _, issue := range issues {
		if _, err := settleReports(ctx, pool, q, bus, e.WorkspaceID, issue, pgtype.UUID{}); err != nil {
			slog.Warn("autopilot report: settle issue", "run_id", runID, "issue_id", util.UUIDToString(issue), "error", err)
		}
	}
}

func notifyAutopilotReport(ctx context.Context, q *db.Queries, pub inbox.Publisher, autopilotID pgtype.UUID, author events.Event, issue db.LockIssueForReportsRow, comment db.Comment, told map[string]bool) error {
	subscribers, err := q.ListAutopilotSubscribers(ctx, autopilotID)
	if err != nil {
		return err
	}
	issueID := util.UUIDToString(comment.IssueID)
	details, _ := json.Marshal(map[string]string{"comment_id": util.UUIDToString(comment.ID)})
	for _, subscriber := range subscribers {
		id := util.UUIDToString(subscriber.UserID)
		if told[id] {
			continue
		}
		_, inserted, err := inbox.Deliver(ctx, q, pub, issueNotification(author, "member", id,
			author.WorkspaceID, issueID, issue.Status, inbox.TypeAutopilotReport, "info", issue.Title, comment.Content, details, nil))
		if err != nil {
			return err
		}
		if inserted {
			told[id] = true
		}
	}
	return nil
}
