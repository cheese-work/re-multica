package handler

import (
	"context"
	"net/http"
	"strings"
	"testing"

	"github.com/multica-ai/multica/server/internal/testutil"
)

func TestConfirmedAnswerKeptForAScopedQuestion(t *testing.T) {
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

	// kept counts the rows for this question that are still in force.
	kept := func() (n int) {
		if err := testPool.QueryRow(t.Context(), `SELECT count(*) FROM confirmed_answer ca JOIN comment c ON c.id = ca.source_comment_id
			WHERE c.parent_id = $1 AND ca.revoked_at IS NULL AND ca.content_md5 = md5(c.content)
			AND ca.scope_repo = 'https://example.com/acme/app' AND ca.scope_path = 'server/export.go'`, question.ID).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	answers := []map[string]any{{"question_id": "scope", "option_ids": []string{"filtered"}}}

	// An agent cannot confirm its own question.
	req := agentRequest(http.MethodPost, "/api/comments/"+question.ID+"/question-answer", map[string]any{"answers": answers}, f.agentID, f.taskID)
	testutil.Call(t, testHandler.AnswerCommentQuestion, withURLParam(req, "commentId", question.ID)).Want(http.StatusForbidden)
	if n := kept(); n != 0 {
		t.Fatalf("agent confirmation was kept: %d rows", n)
	}

	answerQuestion(t, question.ID, answers).Want(http.StatusCreated)
	if n := kept(); n != 1 {
		t.Fatalf("member answer: %d rows", n)
	}

	var sourceID string
	if err := testPool.QueryRow(t.Context(), `SELECT id FROM comment WHERE parent_id = $1`, question.ID).Scan(&sourceID); err != nil {
		t.Fatal(err)
	}
	revoke := func() *testutil.Response {
		req := newRequest(http.MethodDelete, "/api/comments/"+sourceID+"/confirmed-answer", nil)
		return testutil.Call(t, testHandler.RevokeConfirmedAnswer, withURLParam(req, "commentId", sourceID))
	}
	revoke().Want(http.StatusNoContent)
	revoke().Want(http.StatusNotFound)
	if n := kept(); n != 0 {
		t.Fatalf("revoked answer still in force: %d rows", n)
	}
}

func TestScopedQuestionKeepsOnlyConfirmedAnswers(t *testing.T) {
	const repo, path = "https://example.com/acme/app", "server/confirm.go"
	for _, tc := range []struct {
		name    string
		answers []map[string]any
		note    string
		legacy  bool
		want    int
	}{
		{name: "note only", note: "Please clarify"},
		{name: "legacy note only", note: "Please clarify", legacy: true},
		{name: "written answer", answers: []map[string]any{{"question_id": "scope", "other": "Only open orders"}}, want: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newSupplementFixture(t, "claude", "running", false)
			dbfx.Cleanup(t, testutil.DeleteTasksWhere("issue_id = $1"), f.issueID)

			body := exportQuestionBody(f.triggerID)
			body["question"].(map[string]any)["scope"] = map[string]any{
				"repo": repo, "path": path, "blob_sha": strings.Repeat("a", 40),
			}
			question := postAgentComment(t, f.issueID, f.agentID, f.taskID, body)
			answerQuestionWithNote(t, question.ID, tc.answers, tc.note).Want(http.StatusCreated)

			var sourceID string
			dbfx.QueryRow(t, "SELECT id FROM comment WHERE parent_id = $1", question.ID).Scan(&sourceID)
			dbfx.Cleanup(t, "DELETE FROM confirmed_answer WHERE source_comment_id = $1", sourceID)
			if tc.legacy {
				// Recreate the row that older servers kept for a note-only reply.
				dbfx.Exec(t, `INSERT INTO confirmed_answer (workspace_id, scope_repo, scope_path, anchor_blob_sha, source_comment_id, content_md5)
					SELECT workspace_id, $2, $3, $4, id, md5(content) FROM comment WHERE id = $1
					ON CONFLICT (workspace_id, source_comment_id) DO NOTHING`, sourceID, repo, path, strings.Repeat("a", 40))
			} else {
				var kept int
				dbfx.QueryRow(t, "SELECT count(*) FROM confirmed_answer WHERE source_comment_id = $1", sourceID).Scan(&kept)
				if kept != tc.want {
					t.Fatalf("stored %d confirmed answers, want %d", kept, tc.want)
				}
			}

			task, err := testHandler.Queries.GetAgentTask(t.Context(), parseUUID(f.taskID))
			if err != nil {
				t.Fatal(err)
			}
			got := testHandler.claimConfirmedAnswers(t.Context(), task, parseUUID(testWorkspaceID), path, []RepoData{{URL: repo}})
			if len(got) != tc.want {
				t.Fatalf("claimed %d confirmed answers, want %d", len(got), tc.want)
			}
			if tc.want > 0 && !strings.Contains(got[0].Answer, "Other: Only open orders") {
				t.Fatalf("written answer missing from claim: %+v", got)
			}
		})
	}
}
