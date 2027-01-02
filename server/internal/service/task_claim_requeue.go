package service

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"os"
	"time"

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

// Keep the notice tied to this run and reason. The queue watchdog owns
// recovery notifications. Issue-bound Inbox delivery enforces project visibility.
func (s *TaskService) noticeRepeatedClaimRequeue(ctx context.Context, task db.AgentTaskQueue, reason string) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 2*time.Second)
	defer cancel()
	agent, err := s.Queries.GetAgent(ctx, task.AgentID)
	if err == nil {
		runID := util.UUIDToString(task.ID)
		age := max(time.Since(task.CreatedAt.Time), 0).Truncate(time.Minute)
		err = s.noticeRuntimeManagers(ctx, agent.WorkspaceID, task.IssueID, "task_failed",
			"claim_requeue", runID+"/"+reason, agent.Name+"'s run keeps returning to the queue",
			fmt.Sprintf("Run %s has waited %s and was requeued more than ten times for %s. "+
				"Next owner: runtime operator. Check this run's claim history and runtime logs.", runID, age, reason))
	}
	if err != nil {
		slog.Warn("claim requeue Inbox notice failed", "task_id", util.UUIDToString(task.ID), "err", err)
	}
}
