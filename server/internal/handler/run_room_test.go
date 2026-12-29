package handler

import (
	"bytes"
	"log/slog"
	"net/http"
	"strings"
	"testing"

	"github.com/multica-ai/multica/server/internal/middleware"
	"github.com/multica-ai/multica/server/internal/testutil"
	db "github.com/multica-ai/multica/server/pkg/db/generated"
)

func TestRunRoomSnapshot(t *testing.T) {
	room := dbfx.Project(t, "Original project")
	other := dbfx.Project(t, "Updated project")
	runtime := handlerTestRuntimeID(t)
	agent := dbfx.Agent(t, "Room agent", runtime)
	issue := dbfx.Issue(t, "Original issue", testutil.Cols{"project_id": room})
	childIssue := dbfx.Issue(t, "Child issue", testutil.Cols{"project_id": other})
	chatAgent := createHandlerTestAgent(t, "Room chat agent", nil)
	session := createChatSessionWithProjectForTest(t, chatAgent, room)
	squad := dbfx.Squad(t, "Room squad", agent)

	root := dbfx.Task(t, agent, testutil.Cols{
		"issue_id": issue, "status": "failed", "runtime_id": runtime,
		"originator_source": "direct_human", "originator_user_id": testUserID, "accountable_user_id": testUserID,
	})
	chat := sendChatGuidance(t, session, map[string]any{"content": "Chat snapshot"}).TaskID
	dbfx.Exec(t, "UPDATE issue SET project_id = $2 WHERE id = $1", issue, other)

	child := dbfx.Task(t, agent, testutil.Cols{
		"runtime_id": runtime, "issue_id": childIssue, "delegated_from_task_id": root, "squad_id": squad,
		"originator_source": "delegation", "originator_user_id": testUserID, "accountable_user_id": testUserID,
	})
	retry, err := testHandler.Queries.CreateRetryTask(t.Context(), db.CreateRetryTaskParams{ID: parseUUID(root)})
	if err != nil {
		t.Fatal(err)
	}
	dbfx.Cleanup(t, testutil.DeleteTasksWhere("id = $1"), retry.ID)

	for name, id := range map[string]string{"issue": root, "chat": chat, "squad child": child, "retry": uuidToString(retry.ID)} {
		t.Run(name, func(t *testing.T) {
			var project, human string
			dbfx.QueryRow(t, `SELECT run_project_id::text, first_human_id::text FROM agent_task_queue WHERE id = $1`, id).Scan(&project, &human)
			if project != room || human != testUserID {
				t.Fatalf("project/human = %s/%s, want %s/%s", project, human, room, testUserID)
			}
		})
	}

	unattributed := dbfx.Task(t, agent, testutil.Cols{"runtime_id": runtime, "originator_source": "owner_fallback", "accountable_user_id": testUserID})
	var project, human *string
	dbfx.QueryRow(t, `SELECT run_project_id::text, first_human_id::text FROM agent_task_queue WHERE id = $1`, unattributed).Scan(&project, &human)
	if project != nil || human != nil {
		t.Fatalf("project/human should both be unknown: %v/%v", project, human)
	}
}

func TestRunRoomAuditIssueCalls(t *testing.T) {
	privateRoom := func(name string) string {
		id := dbfx.Project(t, name, testutil.Cols{"visibility": "private"})
		dbfx.InsertNoID(t, "project_member", testutil.Cols{
			"workspace_id": testWorkspaceID, "project_id": id, "user_id": testUserID,
		}, "project_id = $1 AND user_id = $2", id, testUserID)
		return id
	}
	room := privateRoom("Fixture source")
	other := privateRoom("Fixture destination")
	open := dbfx.Project(t, "Fixture open")
	const marker = "test-content-excluded-from-audit"
	issue := func(project any) string {
		return dbfx.Issue(t, marker, testutil.Cols{"project_id": project})
	}
	source, private, workspace, unscoped := issue(room), issue(other), issue(open), issue(nil)
	agent := dbfx.Agent(t, "Audit agent", handlerTestRuntimeID(t))
	task := dbfx.Task(t, agent, testutil.Cols{
		"runtime_id": handlerTestRuntimeID(t), "issue_id": source, "status": "running", "originator_source": "direct_human",
		"originator_user_id": testUserID, "accountable_user_id": testUserID,
	})
	token := inboxTaskCredential(t, task, agent, testWorkspaceID, testUserID)
	for _, id := range []string{private, workspace, unscoped} {
		dbfx.Cleanup(t, "DELETE FROM comment WHERE issue_id = $1", id)
	}

	previous := slog.Default()
	var logs bytes.Buffer
	slog.SetDefault(slog.New(slog.NewJSONHandler(&logs, nil)))
	t.Cleanup(func() { slog.SetDefault(previous) })

	for _, tc := range []struct {
		method, issue, target string
		wantAudit             bool
	}{
		{http.MethodGet, source, room, false},
		{http.MethodGet, workspace, open, false},
		{http.MethodGet, private, other, true},
		{http.MethodPost, private, other, true},
		{http.MethodPost, workspace, open, true},
		{http.MethodPost, unscoped, "", true},
	} {
		t.Run(tc.method+"/"+tc.issue, func(t *testing.T) {
			logs.Reset()
			if tc.method == http.MethodGet {
				getIssueThroughMiddleware(t, testHandler, testHandler.Queries, tc.issue, token).Want(http.StatusOK)
			} else {
				req := asRun(newRequest(tc.method, "/api/issues/"+tc.issue, map[string]any{"content": marker}), agent, task)
				req = req.WithContext(middleware.WithPrincipal(req.Context(), middleware.Principal{
					CredentialType: middleware.CredentialTaskToken, TaskID: task, AgentID: agent,
				}))
				testutil.Call(t, testHandler.CreateComment, withURLParam(req, "id", tc.issue)).Want(http.StatusCreated)
			}
			out := logs.String()
			const event = "run room audit would refuse"
			if strings.Contains(out, event) != tc.wantAudit {
				t.Errorf("want audit %v, logs: %s", tc.wantAudit, out)
			}
			if tc.wantAudit && (!strings.Contains(out, task) || !strings.Contains(out, room) ||
				!strings.Contains(out, `"target_project_id":"`+tc.target+`"`) || strings.Contains(out, marker)) {
				t.Errorf("unexpected audit fields: %s", out)
			}
		})
	}
}

func TestRunRoomUnknownClaimStillSucceeds(t *testing.T) {
	runtime := setupWorkspaceMcpClaimFixture(t, t.Context(), "incomplete room snapshot", "")
	dblog := captureSearchLogs(t)

	code, task, body := claimTaskForTest(t, runtime)
	if code != http.StatusOK || task == nil {
		t.Fatalf("claim = %d %s", code, body)
	}
	if out := dblog.String(); !strings.Contains(out, "run room audit incomplete snapshot") ||
		!strings.Contains(out, "task_id="+task.ID) || !strings.Contains(out, `first_human_id=""`) {
		t.Fatalf("missing unknown attribution log: %s", out)
	}
}
