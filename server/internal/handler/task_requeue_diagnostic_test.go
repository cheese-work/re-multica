package handler

import (
	"encoding/json"
	"testing"

	"github.com/multica-ai/multica/server/internal/testutil"
)

func TestProcessCleanupRequeueDiagnostic(t *testing.T) {
	runtime := dbfx.Runtime(t, "RC-661 runtime")
	agent := dbfx.Agent(t, "RC-661 worker", runtime)
	issue := dbfx.Issue(t, "RC-661 review requeued during process cleanup")
	id := parseUUID(dbfx.Task(t, agent, testutil.Cols{"runtime_id": runtime, "issue_id": issue, "status": "queued"}))
	dbfx.Exec(t, "UPDATE agent_task_queue SET status='dispatched', dispatched_at=clock_timestamp() WHERE id=$1", id)
	task, err := testHandler.Queries.GetAgentTask(t.Context(), id)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := testHandler.TaskService.RequeueUnstartedClaim(t.Context(), task, "review runtime"); err != nil {
		t.Fatal(err)
	}
	for attempt := 1; attempt <= 13; attempt++ {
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
		if got := diagnostic.Counts["review runtime"]; got != 1 {
			t.Fatalf("requeue %d: unrelated reason count = %d, want 1", attempt, got)
		}
		if _, err := testHandler.TaskService.RequeueTaskForProcessCleanup(t.Context(), task); err == nil {
			t.Fatal("duplicate delivery of an old claim requeued the task")
		}
	}
}
