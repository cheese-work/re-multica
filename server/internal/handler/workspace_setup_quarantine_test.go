package handler

import (
	"errors"
	"fmt"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/multica-ai/multica/server/internal/featureflags"
	"github.com/multica-ai/multica/server/internal/service"
	"github.com/multica-ai/multica/server/internal/testutil"
	db "github.com/multica-ai/multica/server/pkg/db/generated"
	"github.com/multica-ai/multica/server/pkg/plugincontract"
	"net/http"
	"net/http/httptest"
	"testing"
)

func quarantineWorkspace(t *testing.T) string {
	t.Helper()
	return dbfx.Insert(t, "workspace_setup", testutil.Cols{
		"id": uuid.NewString(), "workspace_id": testWorkspaceID, "owner_id": testUserID,
		"target_id": testWorkspaceID, "idempotency_key": uuid.NewString(),
		"body_fingerprint": "fixture", "plan_revision": "fixture",
		"expires_at": testutil.Raw("now()-interval '1 hour'"),
	})
}

func TestSetupQuarantineQueue(t *testing.T) {
	agent := dbfx.Agent(t, "Quarantined agent", testRuntimeID)
	quarantineWorkspace(t)
	_, err := testPool.Exec(t.Context(), `INSERT INTO agent_task_queue(id,agent_id,runtime_id,status,priority) VALUES($1,$2,$3,'queued',0)`, uuid.NewString(), agent, testRuntimeID)
	if err == nil {
		t.Fatal("unready target accepted a runnable task")
	}
}

func wantSetupQuarantine(t *testing.T, err error) {
	t.Helper()
	var pe *pgconn.PgError
	if !errors.As(err, &pe) || pe.Code != "55000" || pe.Message != "workspace setup is not ready" {
		t.Fatalf("want ledger quarantine, got %v", err)
	}
}

// Test the persistent boundaries themselves: removing a trigger breaks the test
// even when the route's current service wrapper happens to refuse the request.
func TestSetupQuarantineBoundaries(t *testing.T) {
	agent := dbfx.Agent(t, "Guard boundaries", testRuntimeID)
	task := dbfx.Task(t, agent, testutil.Cols{"runtime_id": testRuntimeID})
	ap := dbfx.Insert(t, "autopilot", testutil.Cols{"workspace_id": testWorkspaceID, "title": "Guard", "description": "Guard", "assignee_id": agent, "created_by_type": "member", "created_by_id": testUserID})
	run := dbfx.Insert(t, "autopilot_run", testutil.Cols{"autopilot_id": ap, "source": "manual", "status": "running"})
	issue := dbfx.Issue(t, "Guard wakeup")
	wake := dbfx.Insert(t, "issue_wakeup", testutil.Cols{"id": uuid.NewString(), "workspace_id": testWorkspaceID, "issue_id": issue, "agent_id": agent, "created_by": testUserID, "instruction": "Guard", "kind": "event", "mode": "once"})
	marker := quarantineWorkspace(t)
	for _, flag := range []bool{false, true} {
		withFeatureFlag(t, testHandler, featureflags.WorkspaceOnboarding, flag)
		for _, status := range []string{"queued", "deferred", "dispatched", "running", "waiting_local_directory"} {
			t.Run(fmt.Sprintf("queue/%s/flag=%t", status, flag), func(t *testing.T) {
				_, err := testPool.Exec(t.Context(), `INSERT INTO agent_task_queue(id,agent_id,runtime_id,status,priority) VALUES($1,$2,$3,$4,0)`, uuid.NewString(), agent, testRuntimeID, status)
				wantSetupQuarantine(t, err)
				_, err = testPool.Exec(t.Context(), `UPDATE agent_task_queue SET status=$2 WHERE id=$1`, task, status)
				wantSetupQuarantine(t, err)
			})
		}
		for _, source := range []string{"manual", "schedule", "webhook", "api"} {
			t.Run(fmt.Sprintf("autopilot/%s/flag=%t", source, flag), func(t *testing.T) {
				_, err := testPool.Exec(t.Context(), `INSERT INTO autopilot_run(id,autopilot_id,source,status) VALUES($1,$2,$3,'running')`, uuid.NewString(), ap, source)
				wantSetupQuarantine(t, err)
			})
		}
		_, err := testPool.Exec(t.Context(), `UPDATE autopilot_run SET status='issue_created' WHERE id=$1`, run)
		wantSetupQuarantine(t, err)
		_, err = testPool.Exec(t.Context(), `INSERT INTO webhook_delivery(id,workspace_id,autopilot_id,trigger_id,provider) VALUES($1,$2,$3,$4,'generic')`, uuid.NewString(), testWorkspaceID, ap, uuid.NewString())
		wantSetupQuarantine(t, err)
		_, err = testPool.Exec(t.Context(), `INSERT INTO issue_wakeup_receipt(id,wakeup_id,revision,event_key,event_type,payload) VALUES($1,$2,1,'guard','comment.created','{}')`, uuid.NewString(), wake)
		wantSetupQuarantine(t, err)
		// A forged token workspace cannot hide the task's actual owner workspace.
		_, err = testPool.Exec(t.Context(), `INSERT INTO task_token(id,task_id,agent_id,workspace_id,user_id,token_hash,expires_at) VALUES($1,$2,$3,$4,$5,$6,now()+interval '1 hour')`, uuid.NewString(), task, agent, uuid.NewString(), testUserID, uuid.NewString())
		wantSetupQuarantine(t, err)
	}
	// Lease expiry/release cannot release quarantine; only readiness can.
	for _, lease := range []string{"NULL", "'held-slug'"} {
		dbfx.Exec(t, `UPDATE workspace_setup SET reserved_slug=`+lease+`,expires_at=now()-interval '1 hour' WHERE id=$1`, marker)
		_, err := testPool.Exec(t.Context(), `UPDATE agent_task_queue SET status='dispatched' WHERE id=$1`, task)
		wantSetupQuarantine(t, err)
	}
	dbfx.Exec(t, `UPDATE agent_task_queue SET status='cancelled',completed_at=now() WHERE id=$1`, task)
	dbfx.Exec(t, `UPDATE workspace_setup SET ready_at=now() WHERE id=$1`, marker)
	// Ready target is permitted with onboarding off as well.
	withFeatureFlag(t, testHandler, featureflags.WorkspaceOnboarding, false)
	dbfx.Task(t, agent, testutil.Cols{"runtime_id": testRuntimeID})
}

func TestSetupQuarantineOrdinaryWorkspace(t *testing.T) {
	agent := dbfx.Agent(t, "Ordinary guard control", testRuntimeID)
	// This workspace is only the SOURCE. Neither an unrelated target nor the
	// rollout flag changes ordinary starts.
	marker := quarantineWorkspace(t)
	dbfx.Exec(t, `UPDATE workspace_setup SET target_id=$2 WHERE id=$1`, marker, uuid.NewString())
	for _, flag := range []bool{false, true} {
		withFeatureFlag(t, testHandler, featureflags.WorkspaceOnboarding, flag)
		dbfx.Task(t, agent, testutil.Cols{"runtime_id": testRuntimeID})
	}
}

func TestSetupQuarantineDaemonClaimAndDelivery(t *testing.T) {
	runtime := createClaimReclaimRuntime(t, t.Context(), "Quarantine daemon")
	agent := dbfx.Agent(t, "Quarantine daemon", runtime)
	taskID := dbfx.Task(t, agent, testutil.Cols{"runtime_id": runtime})
	// Simulate an old queued row and an already prepared claim. Both must stop.
	claimed, err := testHandler.TaskService.ClaimTaskForRuntime(t.Context(), parseUUID(runtime))
	if err != nil || claimed == nil {
		t.Fatalf("control claim: %v %v", claimed, err)
	}
	quarantineWorkspace(t)
	_, err = testHandler.TaskService.FinalizeTaskClaim(t.Context(), *claimed, db.CreateTaskTokenParams{
		TaskID: parseUUID(taskID), AgentID: parseUUID(agent), WorkspaceID: parseUUID(testWorkspaceID), UserID: parseUUID(testUserID), TokenHash: uuid.NewString(),
	}, service.CommentDeliveryReceipt{}, false, nil, nil)
	wantSetupQuarantine(t, err)
	req := newOwnerDaemonRequest(http.MethodPost, "/api/daemon/runtimes/"+runtime+"/tasks/claim", nil)
	req.Header.Set("X-Workspace-Setup-Ready", "true")
	w := testutil.Call(t, testHandler.ClaimTaskByRuntime, withURLParam(req, "runtimeId", runtime))
	_ = w
	if n := dbfx.Count(t, `SELECT count(*) FROM task_token WHERE task_id=$1`, taskID); n != 0 {
		t.Fatalf("delivered %d tokens", n)
	}
}

func TestSetupQuarantineChatAndHooks(t *testing.T) {
	agent := dbfx.Agent(t, "Guard chat", testRuntimeID)
	sessionID := createHandlerTestChatSession(t, agent)
	session, err := testHandler.Queries.GetChatSession(t.Context(), parseUUID(sessionID))
	if err != nil {
		t.Fatal(err)
	}
	wake := seedChatWakeup(t, sessionID, agent, testUserID)
	withPluginsV1Flag(t, testHandler, true)
	cleanupPluginInstallations(t)
	installationID := installHookPlugin(t)
	installation, err := testHandler.Queries.GetPluginInstallation(t.Context(), parseUUID(installationID))
	if err != nil {
		t.Fatal(err)
	}
	hook, err := service.FindHook(installation, "summarize")
	if err != nil {
		t.Fatal(err)
	}
	marker := quarantineWorkspace(t)
	_, err = testHandler.TaskService.EnqueueChatTask(t.Context(), session, parseUUID(testUserID), false)
	wantSetupQuarantine(t, err)
	_, err = testPool.Exec(t.Context(), `UPDATE chat_wakeup SET last_fired_at=now() WHERE id=$1`, wake)
	wantSetupQuarantine(t, err)
	for _, trigger := range []string{plugincontract.TriggerManual, plugincontract.TriggerEvent} {
		_, err = testHandler.PluginService.InvokeHook(t.Context(), service.HookInvocation{Installation: installation, Hook: hook, Trigger: trigger}, 1)
		wantSetupQuarantine(t, err)
	}
	// The same chat call really enqueues after readiness; refusal was not an
	// offline runtime, malformed input or a permission failure.
	dbfx.Exec(t, `UPDATE workspace_setup SET ready_at=now() WHERE id=$1`, marker)
	task, err := testHandler.TaskService.EnqueueChatTask(t.Context(), session, parseUUID(testUserID), false)
	if err != nil {
		t.Fatalf("ready chat control: %v", err)
	}
	t.Cleanup(func() { testPool.Exec(t.Context(), `DELETE FROM agent_task_queue WHERE id=$1`, task.ID) })
}

func TestSetupQuarantineIssueStartServices(t *testing.T) {
	agent := dbfx.Agent(t, "Issue guard", testRuntimeID)
	issueID := dbfx.Issue(t, "Issue guard", testutil.Cols{"assignee_type": "agent", "assignee_id": agent, "status": "todo"})
	issue, err := testHandler.Queries.GetIssue(t.Context(), parseUUID(issueID))
	if err != nil {
		t.Fatal(err)
	}
	commentID := dbfx.Comment(t, issueID, "Guard reply")
	marker := quarantineWorkspace(t)
	_, err = testHandler.TaskService.EnqueueTaskForIssue(t.Context(), issue)
	wantSetupQuarantine(t, err)
	_, err = testHandler.TaskService.EnqueueTaskForWorkflowHandoff(t.Context(), issue, "Guard", service.RunActor{UserID: parseUUID(testUserID)})
	wantSetupQuarantine(t, err)
	_, err = testHandler.TaskService.EnqueueTaskForThreadParent(t.Context(), issue, parseUUID(agent), parseUUID(commentID))
	wantSetupQuarantine(t, err)
	dbfx.Exec(t, `UPDATE workspace_setup SET ready_at=now() WHERE id=$1`, marker)
	task, err := testHandler.TaskService.EnqueueTaskForIssue(t.Context(), issue)
	if err != nil {
		t.Fatalf("ready assignment control: %v", err)
	}
	t.Cleanup(func() { testPool.Exec(t.Context(), `DELETE FROM agent_task_queue WHERE id=$1`, task.ID) })
}

// Regression for RC-803 review: staging is inert but still editable.
func TestSetupQuarantineHumanWrites(t *testing.T) {
	for _, action := range []string{"comment", "status", "child-close"} {
		t.Run(action, func(t *testing.T) {
			fx := newChildDoneFixture(t, "in_progress")
			agent := dbfx.Agent(t, "Quarantined wake", testRuntimeID)
			wake := dbfx.Insert(t, "issue_wakeup", testutil.Cols{"id": uuid.NewString(), "workspace_id": testWorkspaceID, "issue_id": fx.parent.ID, "agent_id": agent, "created_by": testUserID, "instruction": "Observe", "kind": "event", "mode": "once", "event_types": testutil.Raw("ARRAY['comment.created','issue.updated']")})
			marker := quarantineWorkspace(t)
			switch action {
			case "comment":
				testutil.Call(t, testHandler.CreateComment, withURLParam(newRequest("POST", "/", map[string]any{"content": "Staging note"}), "id", fx.parent.ID)).Want(http.StatusCreated)
			case "status":
				updateChildStatus(t, fx.parent.ID, "todo")
			case "child-close":
				updateChildStatus(t, fx.child.ID, "done")
				svc := service.IssueWakeupService{Tasks: testHandler.TaskService}
				if err := svc.ProcessChildEvents(t.Context(), parseUUID(fx.parent.ID)); err != nil {
					t.Fatal(err)
				}
				if n := unprocessedChildEvents(t, fx.parent.ID); n != 0 {
					t.Fatalf("pending child events: %d", n)
				}
			}
			if n := dbfx.Count(t, `SELECT count(*) FROM issue_wakeup_receipt WHERE wakeup_id=$1`, wake); n != 0 {
				t.Fatalf("captured %d receipts", n)
			}
			if n := dbfx.Count(t, `SELECT count(*) FROM agent_task_queue WHERE agent_id=$1`, agent); n != 0 {
				t.Fatalf("started %d tasks", n)
			}
			// Ordinary capture resumes after readiness, using the same enabled rule.
			dbfx.Exec(t, `UPDATE workspace_setup SET ready_at=now() WHERE id=$1`, marker)
			dbfx.Comment(t, fx.parent.ID, "Ready control")
			if n := dbfx.Count(t, `SELECT count(*) FROM issue_wakeup_receipt WHERE wakeup_id=$1`, wake); n != 1 {
				t.Fatalf("ready capture: %d", n)
			}
		})
	}
}

func TestSetupQuarantineHTTPConflict(t *testing.T) {
	agent := createWebhookTestAgent(t, "Quarantine conflict")
	ap := createWebhookTestAutopilot(t, agent, "active", "run_only")
	trigger := createWebhookTriggerViaHandler(t, ap)
	quarantineWorkspace(t)
	w := postWebhook(t, *trigger.WebhookToken, map[string]any{"hello": "world"}, nil)
	if w.Code != http.StatusConflict {
		t.Errorf("webhook: %d %s", w.Code, w.Body.String())
	}
	testutil.Call(t, testHandler.TriggerAutopilot, withURLParam(newRequest("POST", "/", nil), "id", ap)).Want(http.StatusConflict)
}

func TestSetupQuarantineErrorClassification(t *testing.T) {
	for _, match := range []bool{false, true} {
		pe := &pgconn.PgError{Code: "55000", ConstraintName: "unrelated", Message: "private database detail"}
		if match {
			pe.ConstraintName = "workspace_setup_not_ready"
		}
		w := httptest.NewRecorder()
		got := writeSetupQuarantineError(w, fmt.Errorf("wrapped: %w", pe))
		if got != match {
			t.Fatalf("classified=%t, want %t", got, match)
		}
		if match && (w.Code != 409 || w.Body.String() != `{"code":"workspace_setup_not_ready","error":"workspace setup is not ready"}`+"\n") {
			t.Fatalf("response %d %s", w.Code, w.Body.String())
		}
	}
}
