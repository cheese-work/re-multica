package handler

import (
	"encoding/json"
	"errors"
	"net/http"
	"testing"
	"time"

	"github.com/go-redis/redismock/v9"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/multica-ai/multica/server/internal/auth"

	"github.com/multica-ai/multica/server/internal/middleware"
	"github.com/multica-ai/multica/server/internal/service"
	"github.com/multica-ai/multica/server/internal/testutil"
	db "github.com/multica-ai/multica/server/pkg/db/generated"
)

func TestPATMissingIdentityRefusesCancellation(t *testing.T) {
	agentID := createHandlerTestAgent(t, "PAT missing identity", []byte("[]"))
	run := createAutopilotRunOnlyTask(t, agentID)
	req := cancelWithPAT(cancelTaskByUserRequest(t, testUserID, run), "")
	var response struct{ Code string }
	testutil.Call(t, testHandler.CancelTaskByUser, req).Want(http.StatusForbidden).JSON(&response)
	if response.Code != "pat_cancel_identity_required" {
		t.Fatalf("refusal code=%q, want pat_cancel_identity_required", response.Code)
	}
	wantRunStatus(t, "missing token identity", run, "queued")
}

func TestPATIssueCancellationRefusesWholeWrite(t *testing.T) {
	seedTestCatalog(t)
	for _, mode := range []string{"reassign", "leave review", "batch reassign", "delete", "batch delete"} {
		t.Run(mode, func(t *testing.T) {
			runtimeID := dbfx.Runtime(t, "PAT issue runtime")
			agentID := dbfx.Agent(t, "PAT issue assignee", runtimeID)
			token := newCancelTestPAT(t)
			newIssue := func() string {
				return dbfx.Issue(t, "PAT cancellation rollback", testutil.Cols{
					"status": "in_review", "assignee_type": "agent", "assignee_id": agentID,
				})
			}
			first := newIssue()
			issues := []string{first}
			runStatuses := make(map[string]string, 4)
			for i := range 4 {
				issue := first
				if i > 0 && (mode == "batch reassign" || mode == "batch delete") {
					issue = newIssue()
					issues = append(issues, issue)
				}
				status := "queued"
				if mode == "delete" || mode == "batch delete" {
					status = "running"
				} else if i > 0 && issue == first {
					status = "deferred"
				}
				run := dbfx.Task(t, agentID, testutil.Cols{
					"issue_id": issue, "runtime_id": runtimeID, "status": status,
				})
				runStatuses[run] = status
			}
			assignee := map[string]any{"assignee_type": "member", "assignee_id": testUserID}
			issuePath := "/api/issues/" + first
			var endpoint http.HandlerFunc
			var req *http.Request
			switch mode {
			case "reassign":
				endpoint, req = testHandler.UpdateIssue, withURLParam(newRequest(http.MethodPut, issuePath, assignee), "id", first)
			case "leave review":
				endpoint, req = testHandler.UpdateIssue, withURLParam(newRequest(http.MethodPut, issuePath, map[string]any{"status": "todo"}), "id", first)
			case "batch reassign":
				endpoint, req = testHandler.BatchUpdateIssues, newRequest(http.MethodPost, "/api/issues/batch-update", map[string]any{"issue_ids": issues, "updates": assignee})
			case "delete":
				endpoint, req = testHandler.DeleteIssue, withURLParam(newRequest(http.MethodDelete, issuePath, nil), "id", first)
			case "batch delete":
				endpoint, req = testHandler.BatchDeleteIssues, newRequest(http.MethodPost, "/api/issues/batch-delete", map[string]any{"issue_ids": issues})
			}
			testutil.Call(t, endpoint, cancelWithPAT(req, token)).Want(http.StatusTooManyRequests)
			for _, id := range issues {
				if status, kind, who := issueStatusAndAssignee(t, id); status != "in_review" || kind != "agent" || who != agentID {
					t.Fatalf("refusal changed issue %s to %s, %s/%s", id, status, kind, who)
				}
			}
			for id, wantStatus := range runStatuses {
				wantRunStatus(t, mode, id, wantStatus)
			}
			assertPATCancellationCount(t, token, 0)
		})
	}
}

func TestPATCommentCancellationRefusesWholeWrite(t *testing.T) {
	for _, edit := range []bool{false, true} {
		name := "delete"
		if edit {
			name = "edit"
		}
		t.Run(name, func(t *testing.T) {
			f := createCommentDeliveryFixture(t, "PAT comment "+name)
			commentID := f.commentID[2]
			var deferredRuns []string
			for range 3 {
				deferredRuns = append(deferredRuns, dbfx.Task(t, f.agentID, testutil.Cols{
					"issue_id": f.issueID, "runtime_id": f.runtimeID, "trigger_comment_id": commentID, "status": "deferred",
				}))
			}
			endpoint, method := testHandler.DeleteComment, http.MethodDelete
			var body any
			if edit {
				endpoint, method, body = testHandler.UpdateComment, http.MethodPut, map[string]any{"content": "edited"}
			}
			req := withURLParam(newRequest(method, "/api/comments/"+commentID, body), "commentId", commentID)
			token := newCancelTestPAT(t)
			testutil.Call(t, endpoint, cancelWithPAT(req, token)).Want(http.StatusTooManyRequests)
			if dbfx.Count(t, `SELECT count(*) FROM comment WHERE id=$1 AND content=$2 AND deleted_at IS NULL`, commentID, f.content[2]) != 1 {
				t.Fatal("refusal changed the comment")
			}
			wantRunStatus(t, name+" comment", f.taskID, "queued")
			for _, id := range deferredRuns {
				wantRunStatus(t, name+" comment", id, "deferred")
			}
			assertPATCancellationCount(t, token, 0)
		})
	}
}

func TestPATProjectCancellationRefusesImplicitChat(t *testing.T) {
	for _, name := range []string{"clear lead", "delete", "archive"} {
		t.Run(name, func(t *testing.T) {
			h, _ := newWorkbenchHandler(t, true)
			agentID := createHandlerTestAgent(t, "Project cancellation lead", []byte("[]"))
			var project ProjectResponse
			testutil.Call(t, h.CreateProject, withMemberEvalCtx(t, newRequest(http.MethodPost, "/api/projects", map[string]any{
				"title": "PAT project rollback", "lead_agent_id": agentID,
			}), testUserID)).Want(http.StatusCreated).JSON(&project)
			cleanupCreatedProject(t, project.ID, project.ChatSessionID)
			if project.ChatSessionID == nil {
				t.Fatal("missing main project chat")
			}
			chatID := *project.ChatSessionID
			runID := dbfx.Task(t, agentID, testutil.Cols{"chat_session_id": chatID, "runtime_id": testRuntimeID})
			endpoint, method := h.UpdateProject, http.MethodPut
			var body any = map[string]any{"lead_agent_id": nil, "title": "changed"}
			switch name {
			case "delete":
				endpoint, method, body = h.DeleteProject, http.MethodDelete, nil
			case "archive":
				endpoint, method, body = h.ArchiveProject, http.MethodPost, nil
				dbfx.Insert(t, "chat_message", testutil.Cols{
					"chat_session_id": chatID, "task_id": runID, "role": "user", "content": "Check in", "message_kind": "project_checkin",
				})
			}
			req := withURLParam(withMemberEvalCtx(t, newRequest(method, "/api/projects/"+project.ID, body), testUserID), "id", project.ID)
			token := newCancelTestPAT(t)
			testutil.Call(t, endpoint, cancelWithPAT(req, token)).Want(http.StatusForbidden)
			if dbfx.Count(t, `SELECT count(*) FROM project WHERE id=$1 AND title=$2 AND lead_agent_id=$3 AND archived_at IS NULL`, project.ID, project.Title, agentID) != 1 ||
				dbfx.Count(t, `SELECT count(*) FROM chat_session WHERE id=$1 AND status <> 'archived'`, chatID) != 1 {
				t.Fatal("refusal changed the project or archived its chat")
			}
			wantRunStatus(t, name, runID, "queued")
			assertPATCancellationCount(t, token, 0)
		})
	}
}

func TestPATRuntimeDeleteRefusesImplicitChat(t *testing.T) {
	runtimeID := createCascadeFixtureRuntime(t, t.Context(), "PAT delete runtime")
	agentID := createCascadeFixtureAgent(t, t.Context(), runtimeID, "PAT delete agent")
	chatID := createHandlerTestChatSession(t, agentID)
	chatRun := dbfx.Task(t, agentID, testutil.Cols{"runtime_id": runtimeID, "chat_session_id": chatID})
	issueRun := dbfx.Task(t, agentID, testutil.Cols{"runtime_id": runtimeID, "issue_id": dbfx.Issue(t, "PAT delete issue")})
	req := withURLParam(newRequest(http.MethodPost, "/api/runtimes/"+runtimeID+"/unbind-agents-and-delete", map[string]any{
		"expected_active_agent_ids": []string{agentID},
	}), "runtimeId", runtimeID)
	token := newCancelTestPAT(t)
	testutil.Call(t, testHandler.UnbindAgentsAndDeleteRuntime, cancelWithPAT(req, token)).Want(http.StatusForbidden)
	if dbfx.Count(t, `SELECT count(*) FROM agent_runtime WHERE id=$1`, runtimeID) != 1 ||
		dbfx.Count(t, `SELECT count(*) FROM agent WHERE id=$1 AND runtime_id=$2`, agentID, runtimeID) != 1 {
		t.Fatal("refusal deleted the runtime or unbound its agent")
	}
	wantRunStatus(t, "runtime chat run", chatRun, "queued")
	wantRunStatus(t, "runtime issue run", issueRun, "queued")
	assertPATCancellationCount(t, token, 0)
}

func TestPATProjectMoveStopsPreviousRunWithoutStatusChange(t *testing.T) {
	seedTestCatalog(t)
	runtimeID := dbfx.Runtime(t, "PAT project move runtime")
	agentID := dbfx.Agent(t, "PAT project move assignee", runtimeID)
	projectID := createWorkflowTestProject(t, "PAT move project")
	setColumnHandoff(t, projectID, "in_progress", map[string]any{"handler": map[string]any{"type": "member", "id": testUserID}}).Want(http.StatusOK)
	issueID := dbfx.Issue(t, "PAT move", testutil.Cols{"status": "in_progress", "assignee_type": "agent", "assignee_id": agentID})
	runID := dbfx.Task(t, agentID, testutil.Cols{
		"issue_id": issueID, "runtime_id": runtimeID, "status": "running", "started_at": time.Now(),
	})
	req := withURLParam(newRequest(http.MethodPut, "/api/issues/"+issueID, map[string]any{
		"project_id": projectID, "enter_workflow_step": true, "stop_previous_assignee_runs": true,
	}), "id", issueID)
	token := newCancelTestPAT(t)
	testutil.Call(t, testHandler.UpdateIssue, cancelWithPAT(req, token)).Want(http.StatusOK)
	if status, kind, who := issueStatusAndAssignee(t, issueID); status != "in_progress" || kind != "member" || who != testUserID {
		t.Fatalf("move left issue at %s, %s/%s", status, kind, who)
	}
	wantRunStatus(t, "previous assignee", runID, "cancelled")
	assertPATCancellationCount(t, token, 1)
}

func assertPATCancellationCount(t *testing.T, token string, want int) {
	t.Helper()
	var got int
	dbfx.QueryRow(t, `SELECT COALESCE(cardinality(cancelled_run_times), 0) FROM personal_access_token WHERE id=$1`, token).Scan(&got)
	if got != want {
		t.Fatalf("recorded %d token cancellations, want %d", got, want)
	}
}

func TestPATDocCancellationRefusesWholeWrite(t *testing.T) {
	for _, mode := range []string{"delete doc", "delete discussion", "move doc", "move folder"} {
		t.Run(mode, func(t *testing.T) {
			var folder DocFolderResponse
			var doc DocResponse
			docBody := map[string]any{"title": "PAT rollback document"}
			if mode == "move folder" {
				testutil.Call(t, testHandler.CreateDocFolder, newRequest(http.MethodPost, "/api/doc-folders", map[string]any{"title": "PAT rollback folder"})).Want(http.StatusCreated).JSON(&folder)
				t.Cleanup(func() { dbfx.Exec(t, `DELETE FROM doc_folder WHERE id=$1`, folder.ID) })
				docBody["folder_id"] = folder.ID
			}
			testutil.Call(t, testHandler.CreateDoc, newRequest(http.MethodPost, "/api/docs", docBody)).Want(http.StatusCreated).JSON(&doc)
			t.Cleanup(func() {
				dbfx.Exec(t, `DELETE FROM doc_revision WHERE doc_id=$1`, doc.ID)
				dbfx.Exec(t, `DELETE FROM doc WHERE id=$1`, doc.ID)
			})
			var discussion DocCommentResponse
			if mode == "delete discussion" {
				testutil.Call(t, testHandler.CreateDocComment, withURLParam(newRequest(http.MethodPost, "/api/docs/"+doc.ID+"/comments", map[string]any{"content": "A discussion"}), "id", doc.ID)).Want(http.StatusCreated).JSON(&discussion)
				t.Cleanup(func() { dbfx.Exec(t, `DELETE FROM doc_comment WHERE id=$1`, discussion.ID) })
			}
			runtimeID := dbfx.Runtime(t, "PAT doc runtime")
			agentID := dbfx.Agent(t, "PAT doc agent", runtimeID)
			var runs []string
			for range 4 {
				cols := testutil.Cols{"doc_id": doc.ID, "runtime_id": runtimeID}
				if discussion.ID != "" {
					cols["doc_thread_id"] = discussion.ID
				}
				runs = append(runs, dbfx.Task(t, agentID, cols))
			}
			path := "/api/docs/" + doc.ID
			endpoint := testHandler.DeleteDoc
			req := withURLParam(newRequest(http.MethodDelete, path, nil), "id", doc.ID)
			private := map[string]any{"visibility": "private"}
			switch mode {
			case "delete discussion":
				endpoint = testHandler.DeleteDocComment
				req = testutil.WithURLParams(newRequest(http.MethodDelete, path+"/comments/"+discussion.ID, nil), "id", doc.ID, "docCommentId", discussion.ID)
			case "move doc":
				endpoint = testHandler.MoveDoc
				req = withURLParam(newRequest(http.MethodPost, path+"/move", private), "id", doc.ID)
			case "move folder":
				endpoint = testHandler.MoveDocFolder
				req = withURLParam(newRequest(http.MethodPost, "/api/doc-folders/"+folder.ID+"/move", private), "id", folder.ID)
			}
			want := http.StatusTooManyRequests
			if mode == "delete doc" {
				want = http.StatusForbidden
			}
			token := newCancelTestPAT(t)
			testutil.Call(t, endpoint, cancelWithPAT(req, token)).Want(want)
			if dbfx.Count(t, `SELECT count(*) FROM doc WHERE id=$1 AND visibility='workspace'`, doc.ID) != 1 {
				t.Fatal("refusal deleted the doc or narrowed its visibility")
			}
			if discussion.ID != "" && dbfx.Count(t, `SELECT count(*) FROM doc_comment WHERE id=$1`, discussion.ID) != 1 {
				t.Fatal("refusal deleted the discussion")
			}
			if folder.ID != "" && dbfx.Count(t, `SELECT count(*) FROM doc_folder WHERE id=$1 AND visibility='workspace'`, folder.ID) != 1 {
				t.Fatal("refusal narrowed the folder's visibility")
			}
			for _, id := range runs {
				wantRunStatus(t, mode, id, "queued")
			}
			assertPATCancellationCount(t, token, 0)
		})
	}
}

func TestPATRuntimeVisibilityRefusesWholeWrite(t *testing.T) {
	runtimeID, ownerID, memberID := runtimeVisibilityFixture(t)
	dbfx.Exec(t, `UPDATE agent_runtime SET visibility='public' WHERE id=$1`, runtimeID)
	agentID := createRuntimePrivacyAgent(t, runtimeID, memberID, "Runtime visibility rollback")
	var runs []string
	for range 4 {
		runs = append(runs, dbfx.Task(t, agentID, testutil.Cols{"runtime_id": runtimeID}))
	}
	token := dbfx.Insert(t, "personal_access_token", testutil.Cols{
		"user_id": ownerID, "name": "cancel limit test", "token_hash": testutil.Raw("gen_random_uuid()::text"), "token_prefix": "mul_test",
	})
	req := withURLParam(newRequestAs(ownerID, http.MethodPost, "/api/runtimes/"+runtimeID+"/revoke-workspace-access", map[string]any{
		"expected_nonowner_agent_ids": []string{agentID}, "expected_task_ids": runs,
	}), "runtimeId", runtimeID)
	ctx := middleware.WithPrincipal(req.Context(), middleware.Principal{CredentialType: middleware.CredentialPAT, UserID: ownerID})
	ctx = middleware.WithPersonalAccessToken(ctx, middleware.PATAuth{TokenID: token, UserID: ownerID})
	testutil.Call(t, testHandler.RevokeRuntimeWorkspaceAccess, req.WithContext(ctx)).Want(http.StatusTooManyRequests)
	if dbfx.Count(t, `SELECT count(*) FROM agent_runtime WHERE id=$1 AND visibility='public'`, runtimeID) != 1 ||
		dbfx.Count(t, `SELECT count(*) FROM agent WHERE id=$1 AND runtime_id=$2`, agentID, runtimeID) != 1 {
		t.Fatal("refusal changed runtime visibility or unbound the agent")
	}
	for _, id := range runs {
		wantRunStatus(t, "runtime visibility", id, "queued")
	}
	assertPATCancellationCount(t, token, 0)
}

func TestPATWorkspaceRevocationRefusesWholeWrite(t *testing.T) {
	f := setupRevocationFixture(t, "pat-revocation-rollback", "pat-revocation-rollback")
	doc := dbfx.Insert(t, "doc", testutil.Cols{
		"workspace_id": f.WorkspaceID, "title": "Revocation rollback", "visibility": "private", "owner_id": f.TargetUserID,
		"created_by_type": "member", "created_by_id": f.TargetUserID, "updated_by_type": "member", "updated_by_id": f.TargetUserID,
	})
	runtime := dbfx.Runtime(t, "Other runtime", testutil.Cols{"workspace_id": f.WorkspaceID, "owner_id": testUserID})
	agent := dbfx.Agent(t, "Other agent", runtime, testutil.Cols{"workspace_id": f.WorkspaceID, "owner_id": testUserID})
	var runs []string
	for range 4 {
		runs = append(runs, dbfx.Task(t, agent, testutil.Cols{"runtime_id": runtime, "doc_id": doc}))
	}
	req := newRequest(http.MethodDelete, "/api/workspaces/"+f.WorkspaceID+"/members/"+f.MemberID, nil)
	req.Header.Set("X-Workspace-ID", f.WorkspaceID)
	req = withURLParams(req, "id", f.WorkspaceID, "memberId", f.MemberID)
	token := newCancelTestPAT(t)
	testutil.Call(t, testHandler.DeleteMember, cancelWithPAT(req, token)).Want(http.StatusTooManyRequests)
	if dbfx.Count(t, `SELECT count(*) FROM member WHERE id=$1`, f.MemberID) != 1 ||
		dbfx.Count(t, `SELECT count(*) FROM doc WHERE id=$1 AND owner_id=$2`, doc, f.TargetUserID) != 1 {
		t.Fatal("refusal removed the member or their private doc")
	}
	for _, run := range runs {
		wantRunStatus(t, "workspace revocation", run, "queued")
	}
	assertPATCancellationCount(t, token, 0)
}

func TestPATWakeupCancellationRefusesWholeWrite(t *testing.T) {
	for _, mode := range []string{"edit", "disable", "delete"} {
		t.Run(mode, func(t *testing.T) {
			issue := dbfx.Issue(t, "PAT wakeup rollback")
			agent := dbfx.Agent(t, "PAT wakeup agent", testRuntimeID)
			body := map[string]any{"agent_id": agent, "kind": "at", "after_seconds": 600, "instruction": "check progress"}
			path := "/api/issues/" + issue + "/wakeups"
			var wake db.IssueWakeup
			testutil.Call(t, testHandler.CreateIssueWakeup, withURLParam(newRequest(http.MethodPost, path, body), "id", issue)).Want(http.StatusCreated).JSON(&wake)
			id := uuidToString(wake.ID)
			dbfx.Cleanup(t, "DELETE FROM issue_wakeup WHERE id=$1", id)
			var runs []string
			for range 4 {
				runs = append(runs, dbfx.Task(t, agent, testutil.Cols{"issue_id": issue, "runtime_id": testRuntimeID, "status": "deferred", "context": map[string]string{"wakeup_id": id}}))
			}
			var endpoint http.HandlerFunc
			var req *http.Request
			switch mode {
			case "edit":
				body["instruction"] = "different instruction"
				endpoint, req = testHandler.CreateIssueWakeup, newRequest(http.MethodPut, path+"/"+id, body)
			case "disable":
				endpoint, req = testHandler.DisableIssueWakeup, newRequest(http.MethodPost, path+"/"+id+"/disable", nil)
			case "delete":
				endpoint, req = testHandler.DeleteIssueWakeup, newRequest(http.MethodDelete, path+"/"+id, nil)
			}
			token := newCancelTestPAT(t)
			testutil.Call(t, endpoint, cancelWithPAT(withURLParams(req, "id", issue, "wakeupID", id), token)).Want(http.StatusTooManyRequests)
			if dbfx.Count(t, `SELECT count(*) FROM issue_wakeup WHERE id=$1 AND enabled AND instruction=$2 AND revision=$3`, id, wake.Instruction, wake.Revision) != 1 {
				t.Fatal("refusal changed the wakeup")
			}
			for _, run := range runs {
				wantRunStatus(t, mode, run, "deferred")
			}
			assertPATCancellationCount(t, token, 0)
		})
	}
}

func TestPATIssueRerunRefusalDoesNotEnqueueReplacement(t *testing.T) {
	seedTestCatalog(t)
	agentID := createHandlerTestAgent(t, "PAT rerun agent", []byte("[]"))
	issueID := dbfx.Issue(t, "PAT rerun rollback", testutil.Cols{
		"status": "in_progress", "assignee_type": "agent", "assignee_id": agentID,
	})
	run := dbfx.Task(t, agentID, testutil.Cols{"issue_id": issueID, "runtime_id": testRuntimeID})
	token := newCancelTestPAT(t)
	dbfx.Exec(t, `UPDATE personal_access_token SET cancelled_run_times=ARRAY[now(), now(), now()] WHERE id=$1`, token)
	req := withURLParam(newRequest(http.MethodPost, "/api/issues/"+issueID+"/rerun", nil), "id", issueID)
	ctx := cancelWithPAT(req, token).Context()
	_, err := testHandler.TaskService.RerunIssue(ctx, parseUUID(issueID), pgtype.UUID{}, pgtype.UUID{}, parseUUID(testUserID), false, nil)
	if !errors.Is(service.PATCancellationRefusal(err), service.ErrPATCancelLimit) {
		t.Fatalf("rerun error=%v, want cancellation limit refusal", err)
	}
	if got := dbfx.Count(t, `SELECT count(*) FROM agent_task_queue WHERE issue_id=$1`, issueID); got != 1 {
		t.Fatalf("issue has %d runs, want only the original queued run", got)
	}
	wantRunStatus(t, "rerun", run, "queued")
	assertPATCancellationCount(t, token, 3)
}

func TestPATWorkflowRemapCancellationRefusesWholeWrite(t *testing.T) {
	seedTestCatalog(t)
	resetDefaultWorkflow(t)
	agent := seededReadyAgentID(t)
	project := createWorkflowTestProject(t, "PAT workflow rollback")
	issue := dbfx.Issue(t, "PAT workflow remap", testutil.Cols{"project_id": project, "status": "in_review"})
	svc := service.IssueWakeupService{Tasks: testHandler.TaskService}
	wakeup, err := svc.Create(t.Context(), parseUUID(issue), parseUUID(testUserID), pgtype.UUID{},
		service.WakeupInput{AgentID: agent, Kind: "at", AfterSeconds: 600, Instruction: "check progress"})
	if err != nil {
		t.Fatal(err)
	}
	dbfx.Cleanup(t, "DELETE FROM issue_wakeup WHERE id=$1", wakeup.ID)
	var runtime string
	dbfx.QueryRow(t, `SELECT runtime_id::text FROM agent WHERE id=$1`, agent).Scan(&runtime)
	run := dbfx.Task(t, agent, testutil.Cols{
		"issue_id": issue, "runtime_id": runtime, "context": map[string]string{"wakeup_id": uuidToString(wakeup.ID)},
	})
	token := newCancelTestPAT(t)
	dbfx.Exec(t, `UPDATE personal_access_token SET cancelled_run_times=ARRAY[now(), now(), now()] WHERE id=$1`, token)
	workflow := createTestWorkflow(t, "PAT workflow "+workflowTestSuffix())
	request := func() *http.Request {
		return withURLParam(workflowRequest(http.MethodPost, "/api/projects/"+project+"/workflow", map[string]any{
			"workflow_id": workflow.ID, "status_mapping": map[string]string{"in_review": "done"},
		}), "id", project)
	}
	testutil.Call(t, testHandler.SetProjectWorkflow, cancelWithPAT(request(), token)).Want(http.StatusInternalServerError)
	if status, _, _ := issueStatusAndAssignee(t, issue); status != "in_review" ||
		dbfx.Count(t, `SELECT count(*) FROM project WHERE id=$1 AND workflow_id IS NULL`, project) != 1 ||
		dbfx.Count(t, `SELECT count(*) FROM issue_wakeup WHERE id=$1 AND enabled`, wakeup.ID) != 1 {
		t.Fatal("refusal changed the workflow, issue status, or wakeup")
	}
	wantRunStatus(t, "workflow remap", run, "queued")
	testutil.Call(t, testHandler.SetProjectWorkflow, request()).Want(http.StatusOK)
	wantRunStatus(t, "browser workflow remap", run, "cancelled")
	assertPATCancellationCount(t, token, 3)
}

func TestPATDaemonCleanupAndCLIStopShareCache(t *testing.T) {
	rawToken := "mul_" + newCancelTestPAT(t)
	hash := auth.HashToken(rawToken)
	token := dbfx.Insert(t, "personal_access_token", testutil.Cols{
		"user_id": testUserID, "name": "shared daemon and CLI", "token_hash": hash,
		"token_prefix": "mul_test", "scopes": []string{auth.PATScopeFull},
	})
	redisClient, cacheMock := redismock.NewClientMock()
	t.Cleanup(func() { _ = redisClient.Close() })
	cache := auth.NewPATCache(redisClient)
	cacheKey := "mul:auth:pat:v4:" + hash
	cacheValue, err := json.Marshal(auth.CachedPAT{
		UserID: testUserID, TokenID: token, TokenName: "shared daemon and CLI",
		TokenPrefix: "mul_test", Scopes: []string{auth.PATScopeFull},
	})
	if err != nil {
		t.Fatal(err)
	}
	cacheMock.ExpectGet(cacheKey).RedisNil()
	cacheMock.ExpectSetNX(cacheKey, string(cacheValue), auth.AuthCacheTTL).SetVal(true)

	runtimeID := dbfx.Runtime(t, "daemon PAT runtime")
	agentID := dbfx.Agent(t, "daemon PAT agent", runtimeID)
	chatID := createHandlerTestChatSession(t, agentID)
	for _, id := range []string{"", chatID} {
		cols := testutil.Cols{"runtime_id": runtimeID}
		if id != "" {
			cols["chat_session_id"] = id
		}
		run := dbfx.Task(t, agentID, cols)
		task, err := testHandler.Queries.GetAgentTask(t.Context(), parseUUID(run))
		if err != nil {
			t.Fatal(err)
		}
		req := newRequest(http.MethodPost, "/api/daemon/tasks/claim", nil)
		req.Header.Set("Authorization", "Bearer "+rawToken)
		endpoint := middleware.DaemonAuth(testHandler.Queries, cache, nil)(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			failure := testHandler.rejectClaimOnWorkspaceMismatch(r.Context(), &task, "", runtimeID, testWorkspaceID, false)
			w.WriteHeader(failure.status)
		}))
		testutil.Call(t, endpoint.ServeHTTP, req).Want(http.StatusInternalServerError)
		wantRunStatus(t, "daemon cleanup", run, "cancelled")
		if dbfx.Count(t, `SELECT count(*) FROM agent_task_queue WHERE id=$1 AND cancelled_by_type='system' AND cancelled_by_id IS NULL`, run) != 1 {
			t.Fatal("daemon cleanup must be recorded as system")
		}
		cacheMock.ExpectGet(cacheKey).SetVal(string(cacheValue))
	}
	assertPATCancellationCount(t, token, 0)

	run := createAutopilotRunOnlyTask(t, agentID)
	req := cancelTaskByUserRequest(t, testUserID, run)
	req.Header.Set("Authorization", "Bearer "+rawToken)
	endpoint := middleware.Auth(testHandler.Queries, cache, nil)(http.HandlerFunc(testHandler.CancelTaskByUser))
	testutil.Call(t, endpoint.ServeHTTP, req).Want(http.StatusOK)
	wantRunStatus(t, "CLI stop", run, "cancelled")
	assertPATCancellationCount(t, token, 1)
	if err := cacheMock.ExpectationsWereMet(); err != nil {
		t.Fatal(err)
	}
}

func TestPATRuntimeProfileDeleteRefusesImplicitChat(t *testing.T) {
	ctx := t.Context()
	profile := insertRuntimeProfileFixture(t, ctx, "PAT profile", "codex", "pat-profile")
	runtimeID := insertProfileRuntimeFixture(t, ctx, profile, "PAT profile runtime", "codex")
	agentID := createCascadeFixtureAgent(t, ctx, runtimeID, "PAT profile agent")
	dbfx.Exec(t, `UPDATE agent SET archived_at=now() WHERE id=$1`, agentID)
	chatID := createHandlerTestChatSession(t, agentID)
	run := dbfx.Task(t, agentID, testutil.Cols{"runtime_id": runtimeID, "chat_session_id": chatID})
	req := withURLParams(newRequest(http.MethodDelete, "/runtime-profiles/"+profile, nil), "id", testWorkspaceID, "profileId", profile)
	token := newCancelTestPAT(t)
	var response struct{ Code string }
	testutil.Call(t, testHandler.DeleteRuntimeProfile, cancelWithPAT(req, token)).Want(http.StatusForbidden).JSON(&response)
	if response.Code != "pat_cancel_chat_session_required" ||
		dbfx.Count(t, `SELECT count(*) FROM runtime_profile WHERE id=$1`, profile) != 1 ||
		dbfx.Count(t, `SELECT count(*) FROM agent_runtime WHERE id=$1`, runtimeID) != 1 ||
		dbfx.Count(t, `SELECT count(*) FROM agent WHERE id=$1 AND runtime_id=$2`, agentID, runtimeID) != 1 {
		t.Fatalf("profile refusal changed state or returned the wrong code: %q", response.Code)
	}
	wantRunStatus(t, "profile chat run", run, "queued")
	assertPATCancellationCount(t, token, 0)
}
