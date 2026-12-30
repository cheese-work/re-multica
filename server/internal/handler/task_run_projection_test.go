package handler

import (
	"net/http"
	"testing"

	"github.com/google/uuid"

	"github.com/multica-ai/multica/server/internal/middleware"
	"github.com/multica-ai/multica/server/internal/testutil"
	db "github.com/multica-ai/multica/server/pkg/db/generated"
	"github.com/multica-ai/multica/server/pkg/protocol"
)

func TestRunTranscriptFollowsWorkspaceReadPolicy(t *testing.T) {
	taskID, _ := seedTranscript(t, "workspace transcript policy")
	guest := dbfx.User(t, "Guest reader", uuid.NewString()+"@example.test")
	dbfx.Member(t, testWorkspaceID, guest, "guest")
	for _, query := range []string{"", "?since=1"} {
		read := func(user string) *http.Request {
			req := withURLParam(asUser(newRequest(http.MethodGet, "/api/tasks/"+taskID+"/messages"+query, nil), user), "taskId", taskID)
			return req.WithContext(middleware.SetMemberContext(req.Context(), testWorkspaceID, db.Member{}))
		}
		t.Run("guest"+query, func(t *testing.T) {
			testutil.Call(t, testHandler.ListTaskMessagesByUser, read(guest)).Want(http.StatusForbidden)
		})
		t.Run("owner"+query, func(t *testing.T) {
			var messages []protocol.TaskMessagePayload
			testutil.Call(t, testHandler.ListTaskMessagesByUser, read(testUserID)).Want(http.StatusOK).JSON(&messages)
			if len(messages) < 2 || messages[len(messages)-2].Input["path"] != "/etc/hosts" || messages[len(messages)-1].Content != "done" {
				t.Fatalf("authorized transcript lost its content: %+v", messages)
			}
		})
	}
}

func TestRunProjectionKeepsIssueHistorySummary(t *testing.T) {
	taskID, issueID := seedTranscript(t, "workspace run details")
	if _, err := testPool.Exec(t.Context(), `UPDATE agent_task_queue
		SET result = '{"output":"sample result"}', error = 'sample error',
		    trigger_summary = 'sample input', handoff_note = 'sample handoff', failure_reason = 'runtime_offline'
		WHERE id = $1`, taskID); err != nil {
		t.Fatal(err)
	}
	guest := dbfx.User(t, "Guest history reader", uuid.NewString()+"@example.test")
	dbfx.Member(t, testWorkspaceID, guest, "guest")
	project := dbfx.Project(t, "Run history")
	addProjectMemberRow(t, project, guest)
	if _, err := testPool.Exec(t.Context(), `UPDATE issue SET project_id = $1 WHERE id = $2`, project, issueID); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name, user string
		full       bool
	}{
		{"guest", guest, false},
		{"owner", testUserID, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			req := withURLParam(asUser(newRequest(http.MethodGet, "/api/issues/"+issueID+"/task-runs", nil), tc.user), "id", issueID)
			var history []AgentTaskResponse
			testutil.Call(t, testHandler.ListTasksByIssue, req).Want(http.StatusOK).JSON(&history)
			for _, run := range history {
				if run.ID != taskID {
					continue
				}
				if run.Status == "" || run.IssueID != issueID {
					t.Fatalf("run lost its summary: %+v", run)
				}
				if tc.full {
					if run.Result == nil || run.Error == nil || run.TriggerSummary == nil || run.HandoffNote == "" || run.FailureReason != "runtime_offline" {
						t.Fatalf("authorized history lost its details: %+v", run)
					}
				} else if run.Result != nil || run.Error != nil || run.TriggerSummary != nil || run.HandoffNote != "" || run.FailureReason != "" {
					t.Fatal("history included details outside the reader's role")
				}
				return
			}
			t.Fatal("run missing from issue history")
		})
	}
}

func TestCancelRunResponsesFollowWorkspaceReadPolicy(t *testing.T) {
	f := newGuestFixture(t)
	runtime := dbfx.Runtime(t, f.marker+" runtime")
	agent := dbfx.Agent(t, f.marker+" worker", runtime, testutil.Cols{"owner_id": f.guest})
	for _, route := range []struct {
		name    string
		handler http.HandlerFunc
		path    func(string) string
	}{
		{"issue cancel", testHandler.CancelTask, func(taskID string) string {
			return "/api/issues/" + f.sharedIssue + "/tasks/" + taskID + "/cancel"
		}},
		{"task cancel", testHandler.CancelTaskByUser, func(taskID string) string {
			return "/api/tasks/" + taskID + "/cancel"
		}},
	} {
		for _, tc := range []struct {
			name, user string
			full       bool
		}{
			{"summary reader", f.guest, false},
			{"full reader", testUserID, true},
		} {
			t.Run(route.name+"/"+tc.name, func(t *testing.T) {
				taskID := dbfx.Task(t, agent, testutil.Cols{
					"issue_id": f.sharedIssue, "status": "queued", "runtime_id": runtime,
					"handoff_note": "sample workflow handoff", "trigger_summary": "sample trigger",
				})
				member, err := testHandler.getWorkspaceMember(t.Context(), tc.user, testWorkspaceID)
				if err != nil {
					t.Fatal(err)
				}
				req := asUser(newRequest(http.MethodPost, route.path(taskID), nil), tc.user)
				req = req.WithContext(middleware.SetMemberContext(req.Context(), testWorkspaceID, member))
				req = withURLParams(req, "id", f.sharedIssue, "taskId", taskID)

				// Exercise the response policy independently of the cancel permission.
				var run AgentTaskResponse
				testutil.Call(t, route.handler, req).Want(http.StatusOK).JSON(&run)
				if run.ID != taskID || run.Status != "cancelled" || run.CancelledBy == nil {
					t.Fatalf("cancel response lost its summary: %+v", run)
				}
				if tc.full {
					if run.HandoffNote != "sample workflow handoff" || run.TriggerSummary == nil || *run.TriggerSummary != "sample trigger" {
						t.Fatalf("cancel response lost authorized details: %+v", run)
					}
				} else if run.HandoffNote != "" || run.TriggerSummary != nil || run.Result != nil || run.Error != nil || run.FailureReason != "" {
					t.Fatal("cancel response included restricted run details")
				}
			})
		}
	}
}
