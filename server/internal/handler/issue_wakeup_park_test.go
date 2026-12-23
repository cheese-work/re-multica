package handler

import (
	"context"
	"net/http"
	"testing"

	"github.com/jackc/pgx/v5/pgtype"
	"github.com/multica-ai/multica/server/internal/service"
	"github.com/multica-ai/multica/server/internal/testutil"
)

// RC-345: parking an issue in backlog or cancelling it ends its wakeups with
// an auditable reason, on every writer, so a parked issue never wakes an agent
// again. An ordinary status change leaves them running.
func TestParkingAnIssueEndsItsWakeups(t *testing.T) {
	ctx := context.Background()
	svc := service.IssueWakeupService{Tasks: testHandler.TaskService}
	agent := dbfx.Agent(t, "wake park", testRuntimeID)
	for _, tc := range []struct {
		status string
		ends   bool
	}{
		{"backlog", true},
		{"cancelled", true},
		{"in_review", false},
	} {
		for _, via := range []string{"update", "batch"} {
			t.Run(tc.status+" via "+via, func(t *testing.T) {
				issue := dbfx.Issue(t, "wake park "+tc.status+via, testutil.Cols{"status": "in_progress"})
				dbfx.Cleanup(t, "DELETE FROM issue_wakeup WHERE issue_id=$1", issue)
				dbfx.Cleanup(t, "DELETE FROM agent_task_queue WHERE issue_id=$1", issue)
				w, err := svc.Create(ctx, parseUUID(issue), parseUUID(testUserID), pgtype.UUID{}, service.WakeupInput{AgentID: agent, Kind: "at", AfterSeconds: 600, Instruction: "check"})
				if err != nil {
					t.Fatal(err)
				}
				pending := dbfx.Task(t, agent, testutil.Cols{"issue_id": issue, "runtime_id": testRuntimeID, "context": `{"wakeup_id":"` + uuidToString(w.ID) + `"}`})

				if via == "update" {
					req := withURLParam(newRequest(http.MethodPut, "/api/issues/"+issue, map[string]any{"status": tc.status}), "id", issue)
					testutil.Call(t, testHandler.UpdateIssue, req).Want(http.StatusOK)
				} else {
					req := newRequest(http.MethodPost, "/api/issues/batch-update", map[string]any{"issue_ids": []string{issue}, "updates": map[string]any{"status": tc.status}})
					testutil.Call(t, testHandler.BatchUpdateIssues, req).Want(http.StatusOK)
				}

				var enabled bool
				var lastError *string
				dbfx.QueryRow(t, "SELECT enabled,last_error FROM issue_wakeup WHERE id=$1", w.ID).Scan(&enabled, &lastError)
				var taskStatus string
				dbfx.QueryRow(t, "SELECT status FROM agent_task_queue WHERE id=$1", pending).Scan(&taskStatus)
				if tc.ends {
					if enabled || lastError == nil || *lastError != "status_parked" || taskStatus != "cancelled" {
						t.Fatalf("parked issue kept its wakeup: enabled=%v last_error=%v run=%s", enabled, lastError, taskStatus)
					}
					return
				}
				if !enabled || taskStatus == "cancelled" {
					t.Fatalf("an ordinary status change ended the wakeup: enabled=%v run=%s", enabled, taskStatus)
				}
			})
		}
	}
}
