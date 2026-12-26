package handler

import (
	"net/http"
	"testing"

	"github.com/multica-ai/multica/server/internal/testutil"
)

func TestTransitionPreviewEvidence(t *testing.T) {
	createTestCustomStatus(t, "cheese_decision", "started")
	gateOn(t)
	for _, name := range []string{"pass", "missing", "stale", "failed step", "member writer", "same agent", "deleted video", "second uncovered", "self hosted uncovered", "gate off"} {
		t.Run(name, func(t *testing.T) {
			issue, _, body := proofFixtureForTest(t, "open")
			dbfx.Exec(t, "UPDATE github_pull_request SET snapshot_head_sha = head_sha, checks_rollup_state = 'SUCCESS' WHERE id IN (SELECT pull_request_id FROM issue_pull_request WHERE issue_id = $1)", issue)
			if name == "failed step" {
				body["steps"] = []map[string]any{{"action": "save", "expected": "toast", "observed": "error", "passed": false}}
			}
			agent := createHandlerTestAgent(t, "preview operator "+workflowTestSuffix(), nil)
			task := createHandlerTestTaskForAgentOnIssue(t, agent, issue)
			if name == "member writer" {
				addProofForTest(t, issue, body).Want(http.StatusCreated)
			} else if name != "missing" {
				addProofForTest(t, issue, body, "X-Actor-Source", "task_token", "X-Agent-ID", agent, "X-Task-ID", task).Want(http.StatusCreated)
			}
			switch name {
			case "stale":
				dbfx.Exec(t, "UPDATE preview_proof SET head_sha = 'old' WHERE issue_id = $1", issue)
			case "deleted video":
				dbfx.Exec(t, "DELETE FROM attachment WHERE issue_id = $1", issue)
			case "second uncovered":
				linkCandidatePRForTest(t, issue, "draft", gateTestHead, "SUCCESS")
			case "self hosted uncovered":
				linkVCSCandidateForTest(t, issue, gateTestHead, "passed")
			case "gate off":
				setTransitionGateForTest(t, map[string]any{"enabled": false})
				dbfx.Exec(t, "DELETE FROM preview_proof WHERE issue_id = $1", issue)
			}
			before := issueRevisionForTest(t, issue)
			beforeTasks := len(issueTasksForTest(t, issue))
			req := newRequest(http.MethodPatch, "/api/issues/"+issue+"?workspace_id="+testWorkspaceID, map[string]any{"status": "cheese_decision", "decision_kind": "gate2_preview"})
			if name == "same agent" {
				req.Header.Set("X-Actor-Source", "task_token")
				req.Header.Set("X-Agent-ID", agent)
				req.Header.Set("X-Task-ID", task)
			}
			resp := testutil.Call(t, testHandler.UpdateIssue, withURLParam(req, "id", issue))
			if name == "pass" || name == "gate off" {
				resp.Want(http.StatusOK)
			} else {
				wantGateRefusal(t, resp, "preview_proof_required")
				if status, assignee, _ := issueStatusAndAssignee(t, issue); status != "in_progress" || assignee != "" || issueRevisionForTest(t, issue) != before || len(issueTasksForTest(t, issue)) != beforeTasks {
					t.Fatal("refusal mutated issue or tasks")
				}
			}
		})
	}
}

func recordGatePreviewForTest(t *testing.T, issue string) {
	t.Helper()
	var url string
	dbfx.QueryRow(t, "SELECT pr.html_url FROM github_pull_request pr JOIN issue_pull_request ipr ON ipr.pull_request_id = pr.id WHERE ipr.issue_id = $1", issue).Scan(&url)
	agent := createHandlerTestAgent(t, "preview operator "+workflowTestSuffix(), nil)
	task := createHandlerTestTaskForAgentOnIssue(t, agent, issue)
	body := map[string]any{"pull_request": url, "head_sha": gateTestHead, "preview_url": "https://preview.example.test", "steps": []map[string]any{{"action": "save", "expected": "toast", "observed": "toast", "passed": true}}, "attachment_ids": []string{proofAttachmentForTest(t, issue, "video/webm")}}
	addProofForTest(t, issue, body, "X-Actor-Source", "task_token", "X-Agent-ID", agent, "X-Task-ID", task).Want(http.StatusCreated)
}

func TestTransitionPreviewRetryAndSelfHosted(t *testing.T) {
	createTestCustomStatus(t, "cheese_decision", "started")
	gateOn(t)
	issue, _, body := proofFixtureForTest(t, "draft")
	dbfx.Exec(t, "UPDATE github_pull_request SET snapshot_head_sha = head_sha, checks_rollup_state = 'SUCCESS' WHERE id IN (SELECT pull_request_id FROM issue_pull_request WHERE issue_id = $1)", issue)
	body["steps"] = []map[string]any{{"action": "save", "expected": "toast", "observed": "error", "passed": false}}
	agent := createHandlerTestAgent(t, "preview retry "+workflowTestSuffix(), nil)
	task := createHandlerTestTaskForAgentOnIssue(t, agent, issue)
	addProofForTest(t, issue, body, "X-Actor-Source", "task_token", "X-Agent-ID", agent, "X-Task-ID", task).Want(http.StatusCreated)
	preview := map[string]any{"status": "cheese_decision", "decision_kind": "gate2_preview"}
	wantGateRefusal(t, updateIssueForTest(t, issue, preview), "preview_proof_required")
	recordGatePreviewForTest(t, issue)
	linkVCSCandidateForTest(t, issue, gateTestHead, "passed")
	wantGateRefusal(t, updateIssueForTest(t, issue, preview), "preview_proof_required")
	body["pull_request"] = "https://git.example.test/acme/vcs/pulls/7"
	body["steps"] = []map[string]any{{"action": "save", "expected": "toast", "observed": "toast", "passed": true}}
	addProofForTest(t, issue, body, "X-Actor-Source", "task_token", "X-Agent-ID", agent, "X-Task-ID", task).Want(http.StatusCreated)
	updateIssueForTest(t, issue, preview).Want(http.StatusOK)
}
