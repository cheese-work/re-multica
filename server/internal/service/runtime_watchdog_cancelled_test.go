package service

import (
	"testing"
	"time"

	"github.com/multica-ai/multica/server/internal/testutil"
	"github.com/multica-ai/multica/server/internal/util"
)

func TestRuntimeWatchdogCancelledIssue(t *testing.T) {
	for _, next := range []string{"none", "queued", "running", "scheduled", "completed"} {
		t.Run(next, func(t *testing.T) {
			f := newFallbackFixture(t, true)
			cancelled := f.now.Add(-30 * time.Second)
			started := cancelled.Add(-68 * time.Second)
			issue := f.fx.Issue(t, "cancelled work", testutil.Cols{
				"status": "in_progress", "assignee_type": "agent", "assignee_id": f.agentID,
				"status_changed_at": started,
			})
			f.queue("cancelled", testutil.Cols{
				"issue_id": issue, "created_at": started, "started_at": started, "completed_at": cancelled,
			})
			want := 0
			switch next {
			case "none":
				want = 1
			case "queued":
				f.queue(next, testutil.Cols{"issue_id": issue, "created_at": f.now, "not_before": f.now.Add(time.Hour)})
			case "running":
				f.queue(next, testutil.Cols{"issue_id": issue, "created_at": f.now, "started_at": f.now})
			case "scheduled":
				f.fx.Cleanup(t, "DELETE FROM issue_wakeup WHERE issue_id=$1", issue)
				wakeCreate(t, principalFixture{Fixture: f.fx}, &IssueWakeupService{Tasks: f.svc}, parseTestUUID(t, issue), WakeupInput{
					AgentID: f.agentID, Kind: "at", AfterSeconds: 3600, Instruction: "Wait",
				})
			case "completed":
				f.queue(next, testutil.Cols{"issue_id": issue, "created_at": f.now, "completed_at": f.now})
			}
			f.watchdog(want)
			f.now = f.now.Add(time.Minute)
			f.watchdog(want)
			if want == 1 {
				if got := f.fx.Count(t, "SELECT count(*) FROM inbox_item WHERE workspace_id=$1 AND issue_id=$2 AND recipient_id=$3 AND details ? 'runtime_stall'", f.fx.WorkspaceID, issue, f.fx.UserID); got != 1 {
					t.Fatalf("issue notices for manager = %d, want 1", got)
				}
				stopped := IssueWakeupService{Tasks: f.svc}
				ws := util.MustParseUUID(f.fx.WorkspaceID)
				f.fx.Cleanup(t, "DELETE FROM issue_label WHERE workspace_id=$1", ws)
				if _, err := stopped.checkStoppedIssues(t.Context(), ws, true, f.now.Add(-stoppedIssueQuiet)); err != nil {
					t.Fatal(err)
				}
				if got := f.fx.Count(t, "SELECT count(*) FROM agent_task_queue WHERE issue_id=$1", issue); got != 1 {
					t.Fatalf("runs after stopped-issue check = %d, want 1", got)
				}
				if got := f.fx.Count(t, "SELECT count(*) FROM issue_to_label il JOIN issue_label l ON l.id=il.label_id WHERE il.issue_id=$1 AND l.name=$2", issue, StoppedIssueLabel); got != 1 {
					t.Fatalf("stopped marks = %d, want 1", got)
				}
			}
		})
	}
}
