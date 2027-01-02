package handler

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/multica-ai/multica/server/internal/testutil"
)

func TestProcessCleanupRequeueDiagnostic(t *testing.T) {
	t.Setenv("MULTICA_FLOW_RECOVERY", "")
	runtime := dbfx.Runtime(t, "RC-661 runtime")
	agent := dbfx.Agent(t, "RC-661 worker", runtime)
	issue := dbfx.Issue(t, "RC-661 review requeued during process cleanup")
	id := parseUUID(dbfx.Task(t, agent, testutil.Cols{"runtime_id": runtime, "issue_id": issue, "status": "queued", "created_at": time.Now().Add(-6 * time.Hour)}))
	dbfx.Exec(t, "UPDATE agent_task_queue SET status='dispatched', dispatched_at=clock_timestamp() WHERE id=$1", id)
	task, err := testHandler.Queries.GetAgentTask(t.Context(), id)
	if err != nil {
		t.Fatal(err)
	}
	if requeued, err := testHandler.delayClaimRetry(t.Context(), &task, time.Second, claimRetryClearFailure, "review CI wait", map[string]any{}); err != nil || !requeued {
		t.Fatalf("delay claim retry: requeued=%t err=%v", requeued, err)
	}
	noticeKey := uuidToString(id) + "/process cleanup"
	dbfx.Cleanup(t, "DELETE FROM inbox_item WHERE workspace_id=$1 AND details->>'claim_requeue'=$2", testWorkspaceID, noticeKey)
	var newer string
	for attempt := 1; attempt <= 130; attempt++ {
		if attempt == 11 {
			t.Setenv("MULTICA_FLOW_RECOVERY", "enabled")
		}
		dbfx.Exec(t, "UPDATE agent_task_queue SET status='dispatched', dispatched_at=clock_timestamp() WHERE id=$1", id)
		task, err := testHandler.Queries.GetAgentTask(t.Context(), id)
		if err != nil {
			t.Fatal(err)
		}
		requeued, err := testHandler.TaskService.RequeueTaskForProcessCleanup(t.Context(), task)
		if err != nil {
			t.Fatal(err)
		}
		var diagnostic struct {
			Counts map[string]int `json:"claim_requeue_counts"`
		}
		if err := json.Unmarshal(requeued.Context, &diagnostic); err != nil {
			t.Fatal(err)
		}
		if got, want := diagnostic.Counts["process cleanup"], min(attempt, 12); got != want {
			t.Fatalf("requeue %d: stored count = %d, want %d", attempt, got, want)
		}
		if got := diagnostic.Counts["review CI wait"]; got != 1 {
			t.Fatalf("requeue %d: unrelated reason count = %d, want 1", attempt, got)
		}
		if _, err := testHandler.TaskService.RequeueTaskForProcessCleanup(t.Context(), task); err == nil {
			t.Fatal("duplicate delivery of an old claim requeued the task")
		}
		if attempt == 12 {
			newer = dbfx.Task(t, agent, testutil.Cols{"runtime_id": runtime, "issue_id": issue, "status": "running", "started_at": time.Now()})
		}
		if attempt == 13 {
			dbfx.Exec(t, "UPDATE agent_task_queue SET status='completed', completed_at=clock_timestamp() WHERE id=$1", newer)
		}
		var count int
		dbfx.QueryRow(t, "SELECT count(*) FROM inbox_item WHERE workspace_id=$1 AND recipient_id=$2 AND NOT archived AND details->>'claim_requeue'=$3",
			testWorkspaceID, testUserID, noticeKey).Scan(&count)
		want := 0
		if attempt >= 11 {
			want = 1
		}
		if count != want {
			t.Fatalf("requeue %d: Inbox notices = %d, want %d", attempt, count, want)
		}
	}
	var body string
	dbfx.QueryRow(t, "SELECT body FROM inbox_item WHERE workspace_id=$1 AND recipient_id=$2 AND NOT archived AND details->>'claim_requeue'=$3 AND issue_id=$4",
		testWorkspaceID, testUserID, noticeKey, issue).Scan(&body)
	for _, field := range []string{uuidToString(id), "6h", "process cleanup", "runtime operator"} {
		if !strings.Contains(body, field) {
			t.Errorf("notice missing %q: %q", field, body)
		}
	}
}
