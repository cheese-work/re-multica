package handler

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/multica-ai/multica/server/internal/featureflags"
	"github.com/multica-ai/multica/server/internal/testutil"
	"github.com/multica-ai/multica/server/pkg/featureflag"
	"github.com/multica-ai/multica/server/pkg/taskfailure"
)

func TestClaimExternalRunRequiresVerifiedIsolation(t *testing.T) {
	previous := testHandler.FeatureFlags
	flags := featureflag.NewStaticProvider()
	flags.Set(featureflags.ExternalRunIsolation, featureflag.Rule{Default: true})
	testHandler.FeatureFlags = featureflag.NewService(flags)
	t.Cleanup(func() { testHandler.FeatureFlags = previous })

	t.Run("pilot pin cannot authorize an external run", func(t *testing.T) {
		standard := dbfx.Runtime(t, "Standard", testutil.Cols{"provider": "codex"})
		reserved := dbfx.Runtime(t, "Reserved", testutil.Cols{"provider": "codex", "pilot_generation": 1})
		agent := dbfx.Agent(t, "Pinned agent", standard)
		issue := dbfx.Issue(t, "External issue", testutil.Cols{"origin_type": "slack_chat"})
		dbfx.Exec(t, `INSERT INTO pilot_runtime_pin (workspace_id, issue_id, agent_id, runtime_id, generation, model)
			VALUES ($1, $2, $3, $4, 1, 'approved-model')`, testWorkspaceID, issue, agent, reserved)
		dbfx.Cleanup(t, "DELETE FROM pilot_runtime_pin WHERE issue_id = $1", issue)
		task := dbfx.Task(t, agent, testutil.Cols{"issue_id": issue, "runtime_id": standard})

		var response struct {
			Tasks []AgentTaskResponse `json:"tasks"`
		}
		testutil.Call(t, testHandler.ClaimTasksByRuntime, batchClaimRequest(testWorkspaceID, []string{reserved}, 1, "")).
			Want(http.StatusOK).JSON(&response)
		if len(response.Tasks) != 0 {
			t.Fatal("reserved runtime claimed an external task")
		}
		assertExternalRunRefused(t, task)
	})

	t.Run("legacy claim refuses a channel-connected agent", func(t *testing.T) {
		runtimeID := createClaimReclaimRuntime(t, t.Context(), "External isolation legacy runtime")
		agentID, issueID := createClaimReclaimAgentAndIssue(t, t.Context(), runtimeID, "Channel-connected agent")
		dbfx.Exec(t, `
            INSERT INTO channel_installation (workspace_id, agent_id, channel_type, installer_user_id)
            VALUES ($1, $2, 'telegram', $3)
        `, testWorkspaceID, agentID, testUserID)
		taskID := seedQueuedIssueTask(t, t.Context(), agentID, runtimeID, issueID)
		dbfx.Exec(t, `UPDATE agent_runtime SET metadata = '{"sandboxed":true}' WHERE id = $1`, runtimeID)

		req := withURLParam(newOwnerDaemonRequest(http.MethodPost, "/api/daemon/runtimes/"+runtimeID+"/tasks/claim", nil), "runtimeId", runtimeID)
		w := testutil.Call(t, testHandler.ClaimTaskByRuntime, req).Want(http.StatusOK)
		if body := strings.TrimSpace(w.Body.String()); body != `{"task":null}` {
			t.Fatal("legacy claim delivered the task")
		}
		assertExternalRunRefused(t, taskID)
	})

	t.Run("legacy claim refuses a webhook issue after the autopilot is paused", func(t *testing.T) {
		runtimeID := createClaimReclaimRuntime(t, t.Context(), "External isolation webhook runtime")
		agentID, issueID := createClaimReclaimAgentAndIssue(t, t.Context(), runtimeID, "Webhook issue agent")
		var autopilotID string
		dbfx.QueryRow(t, `
			INSERT INTO autopilot (workspace_id, title, assignee_id, status, created_by_type, created_by_id)
			VALUES ($1, 'Webhook fixture', $2, 'paused', 'member', $3)
			RETURNING id
		`, testWorkspaceID, agentID, testUserID).Scan(&autopilotID)
		dbfx.Exec(t, `
			INSERT INTO autopilot_run (autopilot_id, source, status, issue_id)
			VALUES ($1, 'webhook', 'issue_created', $2)
		`, autopilotID, issueID)
		taskID := seedQueuedIssueTask(t, t.Context(), agentID, runtimeID, issueID)

		req := withURLParam(newOwnerDaemonRequest(http.MethodPost, "/api/daemon/runtimes/"+runtimeID+"/tasks/claim", nil), "runtimeId", runtimeID)
		w := testutil.Call(t, testHandler.ClaimTaskByRuntime, req).Want(http.StatusOK)
		if body := strings.TrimSpace(w.Body.String()); body != `{"task":null}` {
			t.Fatal("legacy claim delivered the webhook task")
		}
		assertExternalRunRefused(t, taskID)
	})

	t.Run("batch claim refuses a delegated channel run and keeps an internal run", func(t *testing.T) {
		runtimeID := createClaimReclaimRuntime(t, t.Context(), "External isolation batch runtime")
		agentID, issueID := createClaimReclaimAgentAndIssue(t, t.Context(), runtimeID, "External lineage")
		dbfx.Exec(t, `UPDATE issue SET origin_type = 'slack_chat' WHERE id = $1`, issueID)
		sourceID := seedQueuedIssueTask(t, t.Context(), agentID, runtimeID, issueID)
		dbfx.Exec(t, `UPDATE agent_task_queue SET status = 'completed' WHERE id = $1`, sourceID)

		delegatedAgentID, delegatedIssueID := createClaimReclaimAgentAndIssue(t, t.Context(), runtimeID, "Delegation destination")
		delegatedID := seedQueuedIssueTask(t, t.Context(), delegatedAgentID, runtimeID, delegatedIssueID)
		dbfx.Exec(t, `UPDATE agent_task_queue SET delegated_from_task_id = $2 WHERE id = $1`, delegatedID, sourceID)
		internalAgentID, internalIssueID := createClaimReclaimAgentAndIssue(t, t.Context(), runtimeID, "Internal agent")
		internalID := seedQueuedIssueTask(t, t.Context(), internalAgentID, runtimeID, internalIssueID)

		w := postBatchClaim(t, testWorkspaceID, []string{runtimeID}, 2)
		if w.Code != http.StatusOK {
			t.Fatalf("batch claim status = %d", w.Code)
		}
		var response batchClaimResponse
		if err := json.Unmarshal(w.Body.Bytes(), &response); err != nil {
			t.Fatalf("decode batch claim: %v", err)
		}
		if len(response.Tasks) != 1 || response.Tasks[0].ID != internalID {
			t.Fatal("batch claim did not deliver only the internal task")
		}
		assertExternalRunRefused(t, delegatedID)

		var recoveryID string
		dbfx.QueryRow(t, `SELECT id FROM agent_task_queue WHERE delegated_from_task_id = $1`, delegatedID).Scan(&recoveryID)
		w = postBatchClaim(t, testWorkspaceID, []string{runtimeID}, 1)
		if w.Code != http.StatusOK {
			t.Fatalf("recovery claim status = %d", w.Code)
		}
		if err := json.Unmarshal(w.Body.Bytes(), &response); err != nil || len(response.Tasks) != 0 {
			t.Fatal("batch claim delivered delegated failure recovery")
		}
		assertExternalRunRefused(t, recoveryID)
	})
}

func assertExternalRunRefused(t *testing.T, taskID string) {
	t.Helper()
	var status, reason, message string
	var hasToken bool
	dbfx.QueryRow(t, `
        SELECT status, failure_reason, error, EXISTS(SELECT 1 FROM task_token WHERE task_id = $1)
        FROM agent_task_queue WHERE id = $1
    `, taskID).Scan(&status, &reason, &message, &hasToken)
	if status != "failed" || reason != taskfailure.ReasonRuntimeAccessDenied.String() || !strings.Contains(message, "verified isolated runtime") || hasToken {
		t.Fatalf("task status = %s, reason = %s, isolation explanation = %t, token persisted = %t", status, reason, strings.Contains(message, "verified isolated runtime"), hasToken)
	}
}
