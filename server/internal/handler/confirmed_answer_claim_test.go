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
	body["question"].(map[string]any)["scope"] = map[string]any{
		"repo": "https://example.com/acme/app.git", "path": "server/export.go", "blob_sha": strings.Repeat("a", 40),
	}
	question := postAgentComment(t, f.issueID, f.agentID, f.taskID, body)
	if !strings.Contains(question.Content, "`server/export.go` until the file changes") {
		t.Fatalf("the card must say the answer is kept: %q", question.Content)
	}
	t.Cleanup(func() {
		_, _ = testPool.Exec(context.Background(), `DELETE FROM confirmed_answer WHERE workspace_id = $1`, testWorkspaceID)
	})

	claimed := func(trigger string, repos ...string) []ConfirmedAnswerData {
		var data []RepoData
		for _, url := range repos {
			data = append(data, RepoData{URL: url})
		}
		return testHandler.claimConfirmedAnswers(t.Context(), parseUUID(f.issueID), parseUUID(testWorkspaceID), trigger, data)
	}
	const repo, named = "https://example.com/acme/app", "Please check server/export.go."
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
	if got := claimed(named, "https://example.com/acme/other"); len(got) != 0 {
		t.Fatalf("repository no longer attached: %+v", got)
	}
	if got := claimed("see old/server/export.go and server/export.go.bak", repo); len(got) != 0 {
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
		VALUES ($1, 'https://example.com/acme/app', 'server/export.go', 'abc', gen_random_uuid(), '')`, testWorkspaceID)

	createCommentTriggeredClaimTask(t, ctx, agentID, runtimeID, issueID, nil)
	code, task, body := claimTaskForTest(t, runtimeID)
	if task == nil || len(task.ConfirmedAnswers) != 1 || task.ConfirmedAnswers[0].Path != "server/export.go" {
		t.Fatalf("claim %d: %s", code, body)
	}
}
