package handler

import (
	"context"
	"net/http"
	"strings"
	"testing"

	"github.com/multica-ai/multica/server/internal/testutil"
)

func TestConfirmedAnswerReachesOnlyMatchingClaims(t *testing.T) {
	f := newSupplementFixture(t, "claude", "running", false)
	dbfx.Cleanup(t, testutil.DeleteTasksWhere(`issue_id = $1`), f.issueID)

	body := exportQuestionBody(f.triggerID)
	card := body["question"].(map[string]any)
	card["questions"].([]map[string]any)[0]["title"] = "What should server/order_export.go export?"
	card["scope"] = map[string]any{
		"repo": "https://example.com/acme/app.git", "path": "server/order_export.go", "blob_sha": strings.Repeat("a", 40),
	}
	question := postAgentComment(t, f.issueID, f.agentID, f.taskID, body)
	if !strings.Contains(question.Content, "`server/order_export.go` until the file changes") {
		t.Fatalf("the card must say the answer is kept: %q", question.Content)
	}
	t.Cleanup(func() {
		_, _ = testPool.Exec(context.Background(), `DELETE FROM confirmed_answer WHERE workspace_id = $1`, testWorkspaceID)
	})

	task, err := testHandler.Queries.GetAgentTask(t.Context(), parseUUID(f.taskID))
	if err != nil {
		t.Fatal(err)
	}
	claimed := func(trigger string, repos ...string) []ConfirmedAnswerData {
		var data []RepoData
		for _, url := range repos {
			data = append(data, RepoData{URL: url})
		}
		return testHandler.claimConfirmedAnswers(t.Context(), task, parseUUID(testWorkspaceID), trigger, data)
	}
	const repo, named = "https://example.com/acme/app", "Please check server/order_export.go."
	answers := []map[string]any{{"question_id": "scope", "option_ids": []string{"filtered"}}}

	// An agent cannot confirm its own question.
	req := agentRequest(http.MethodPost, "/api/comments/"+question.ID+"/question-answer", map[string]any{"answers": answers}, f.agentID, f.taskID)
	testutil.Call(t, testHandler.AnswerCommentQuestion, withURLParam(req, "commentId", question.ID)).Want(http.StatusForbidden)
	if got := claimed(named, repo); len(got) != 0 {
		t.Fatalf("agent confirmation was kept: %+v", got)
	}

	answerQuestion(t, question.ID, answers).Want(http.StatusCreated)

	got := claimed(named, repo)
	if len(got) != 1 || !strings.Contains(got[0].Answer, "Current filter") || got[0].Repo != repo {
		t.Fatalf("kept answer = %+v", got)
	}
	var trigger string
	dbfx.QueryRow(t, "SELECT content FROM comment WHERE id = $1", got[0].SourceCommentID).Scan(&trigger)
	if !strings.Contains(trigger, "server/order\\_export.go") {
		t.Fatalf("answer comment did not escape the path: %q", trigger)
	}
	if escaped := claimed(trigger, repo); len(escaped) != 1 || escaped[0] != got[0] {
		t.Fatalf("escaped path in answer comment: %+v", escaped)
	}
	if got := claimed(named, "https://example.com/acme/other"); len(got) != 0 {
		t.Fatalf("repository no longer attached: %+v", got)
	}
	if got := claimed("see old/server/order_export.go and server/order_export.go.bak", repo); len(got) != 0 {
		t.Fatalf("a longer path matched: %+v", got)
	}

	sourceID := got[0].SourceCommentID
	revoke := func() *testutil.Response {
		req := newRequest(http.MethodDelete, "/api/comments/"+sourceID+"/confirmed-answer", nil)
		return testutil.Call(t, testHandler.RevokeConfirmedAnswer, withURLParam(req, "commentId", sourceID))
	}
	revoke().Want(http.StatusNoContent)
	revoke().Want(http.StatusNotFound)
	if got := claimed(named, repo); len(got) != 1 || got[0].Answer != "" {
		t.Fatalf("revoked answer still carries text: %+v", got)
	}

	// Deleting the answer drops the kept row with it.
	req = newRequest(http.MethodDelete, "/api/comments/"+sourceID, nil)
	testutil.Call(t, testHandler.DeleteComment, withURLParam(req, "commentId", sourceID)).Want(http.StatusNoContent)
	var kept int
	dbfx.QueryRow(t, `SELECT count(*) FROM confirmed_answer WHERE source_comment_id = $1`, sourceID).Scan(&kept)
	if kept != 0 {
		t.Fatalf("deleted answer left %d kept row(s)", kept)
	}
}

func TestClaimTaskByRuntime_CarriesConfirmedAnswers(t *testing.T) {
	if testHandler == nil || testPool == nil {
		t.Skip("database not available")
	}
	ctx := context.Background()
	runtimeID := createClaimReclaimRuntime(t, ctx, "Confirmed answer runtime")
	agentID, issueID := createClaimReclaimAgentAndIssue(t, ctx, runtimeID, "Confirmed answer agent")
	dbfx.Exec(t, `UPDATE workspace SET repos = $1 WHERE id = $2`, []byte(`[{"url":"https://example.com/acme/app"}]`), testWorkspaceID)
	t.Cleanup(func() {
		dbfx.Exec(t, `UPDATE workspace SET repos = '[]' WHERE id = $1`, testWorkspaceID)
		dbfx.Exec(t, `DELETE FROM confirmed_answer WHERE workspace_id = $1`, testWorkspaceID)
	})
	dbfx.Exec(t, `UPDATE issue SET title = 'Change server/export.go' WHERE id = $1`, issueID)
	dbfx.Exec(t, `INSERT INTO confirmed_answer (workspace_id, scope_repo, scope_path, anchor_blob_sha, source_comment_id, content_md5)
		VALUES ($1, 'https://example.com/acme/app', 'server/export.go', 'abc', $2, '')`, testWorkspaceID, dbfx.Comment(t, issueID, "an answer"))
	dbfx.Exec(t, `UPDATE comment SET question_answer = '{"answers":[{"other":"an answer"}]}' WHERE issue_id = $1 AND content = 'an answer'`, issueID)

	createCommentTriggeredClaimTask(t, ctx, agentID, runtimeID, issueID, nil)
	code, task, body := claimTaskForTest(t, runtimeID)
	if task == nil || len(task.ConfirmedAnswers) != 1 || task.ConfirmedAnswers[0].Path != "server/export.go" {
		t.Fatalf("claim %d: %s", code, body)
	}
}

// An answer given inside a private project stays inside it.
func TestClaimConfirmedAnswers_RespectPrivateProjects(t *testing.T) {
	if testHandler == nil || testPool == nil {
		t.Skip("database not available")
	}
	ctx := context.Background()
	f := newPrivateProjectFixture(t)
	runtimeID := createClaimReclaimRuntime(t, ctx, "Private answer runtime")
	dbfx.Exec(t, `UPDATE workspace SET repos = $1 WHERE id = $2`, []byte(`[{"url":"https://example.com/acme/app"}]`), testWorkspaceID)
	t.Cleanup(func() {
		dbfx.Exec(t, `UPDATE workspace SET repos = '[]' WHERE id = $1`, testWorkspaceID)
		dbfx.Exec(t, `DELETE FROM confirmed_answer WHERE workspace_id = $1`, testWorkspaceID)
	})
	dbfx.Exec(t, `UPDATE comment SET question_answer = '{"answers":[{"other":"private answer"}]}' WHERE id = $1`, f.secretComment)
	dbfx.Exec(t, `INSERT INTO confirmed_answer (workspace_id, scope_repo, scope_path, anchor_blob_sha, source_comment_id, content_md5)
		SELECT workspace_id, 'https://example.com/acme/app', 'server/private.go', 'abc', id, md5(content) FROM comment WHERE id = $1`, f.secretComment)

	for _, tc := range []struct {
		name, originator string
		want             int
	}{{"outsider", f.outsider, 0}, {"member", f.insider, 1}} {
		agentID, issueID := createClaimReclaimAgentAndIssue(t, ctx, runtimeID, "Private answer "+tc.name)
		dbfx.Exec(t, `UPDATE issue SET title = 'Change server/private.go' WHERE id = $1`, issueID)
		taskID, _ := createCommentTriggeredClaimTask(t, ctx, agentID, runtimeID, issueID, nil)
		dbfx.Exec(t, `UPDATE agent_task_queue SET originator_user_id = $1, accountable_user_id = $1 WHERE id = $2`, tc.originator, taskID)

		code, task, body := claimTaskForTest(t, runtimeID)
		if task == nil || task.ID != taskID || len(task.ConfirmedAnswers) != tc.want {
			t.Errorf("%s: claim %d: %s", tc.name, code, body)
		}
		dbfx.Exec(t, `UPDATE agent_task_queue SET status = 'completed' WHERE id = $1`, taskID)
	}
}
