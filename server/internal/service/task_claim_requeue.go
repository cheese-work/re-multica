package service

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"os"
	"time"

	"github.com/jackc/pgx/v5/pgtype"
	"github.com/multica-ai/multica/server/internal/util"
	db "github.com/multica-ai/multica/server/pkg/db/generated"
)

func (s *TaskService) observeRepeatedClaimRequeue(ctx context.Context, requeued db.AgentTaskQueue, reason string) {
	var diagnostic struct {
		Counts map[string]int `json:"claim_requeue_counts"`
	}
	if json.Unmarshal(requeued.Context, &diagnostic) == nil {
		count := diagnostic.Counts[reason]
		if count == 11 {
			slog.Warn("claim requeue Inbox candidate", "task_id", util.UUIDToString(requeued.ID),
				"issue_id", util.UUIDToString(requeued.IssueID), "reason", reason, "requeues", count)
		}
		if count >= 11 && os.Getenv("MULTICA_FLOW_RECOVERY") == "enabled" {
			s.noticeRepeatedClaimRequeue(ctx, requeued, reason)
		}
	}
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
