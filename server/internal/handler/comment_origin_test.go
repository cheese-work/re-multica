package handler

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/multica-ai/multica/server/internal/middleware"
	"github.com/multica-ai/multica/server/internal/testutil"
)

func originSessionRequest(method, path string, body any) *http.Request {
	r := newRequest(method, path, body)
	return r.WithContext(middleware.WithLoginSession(r.Context()))
}

func originTokenRequest(method, path string, body any) *http.Request {
	r := newRequest(method, path, body)
	return r.WithContext(middleware.WithPersonalAccessToken(r.Context(), middleware.PATAuth{UserID: testUserID}))
}

func TestCommentOriginFollowsCredential(t *testing.T) {
	issueID := createTestIssue(t, "comment origin", "todo", "medium")
	t.Cleanup(func() { deleteTestIssue(t, issueID) })

	create := func(build func(string, string, any) *http.Request) CommentResponse {
		t.Helper()
		w := httptest.NewRecorder()
		// A client's own claim about the origin is ignored.
		req := build("POST", "/api/issues/"+issueID+"/comments", map[string]any{
			"content":      "origin",
			"actor_source": "session",
		})
		testHandler.CreateComment(w, withURLParam(req, "id", issueID))
		if w.Code != http.StatusCreated {
			t.Fatalf("CreateComment: %d %s", w.Code, w.Body.String())
		}
		var c CommentResponse
		if err := json.NewDecoder(w.Body).Decode(&c); err != nil {
			t.Fatal(err)
		}
		return c
	}
	edit := func(build func(string, string, any) *http.Request, id, content string) CommentResponse {
		t.Helper()
		w := httptest.NewRecorder()
		req := build("PUT", "/api/comments/"+id, map[string]any{"content": content})
		testHandler.UpdateComment(w, withURLParam(req, "commentId", id))
		if w.Code != http.StatusOK {
			t.Fatalf("UpdateComment: %d %s", w.Code, w.Body.String())
		}
		var c CommentResponse
		if err := json.NewDecoder(w.Body).Decode(&c); err != nil {
			t.Fatal(err)
		}
		return c
	}
	check := func(step string, c CommentResponse, want string) {
		t.Helper()
		got := ""
		if c.ActorSource != nil {
			got = *c.ActorSource
		}
		if got != want {
			t.Errorf("%s: actor_source = %q, want %q", step, got, want)
		}
	}

	check("unmarked create", create(newRequest), "")
	check("token create", create(originTokenRequest), "token")
	app := create(originSessionRequest)
	check("session create", app, "session")
	check("token edit of a session comment", edit(originTokenRequest, app.ID, "rewritten"), "token")
	check("session edit keeps the token origin", edit(originSessionRequest, app.ID, "typed over"), "token")
}

// The other member writes: each records the credential of its own request.
func TestCommentOriginOfOtherMemberWrites(t *testing.T) {
	check := func(step string, c CommentResponse, want string) {
		t.Helper()
		got := ""
		if c.ActorSource != nil {
			got = *c.ActorSource
		}
		if got != want {
			t.Errorf("%s: actor_source = %q, want %q", step, got, want)
		}
	}

	t.Run("message to a running turn", func(t *testing.T) {
		f := newSupplementFixture(t, "codex", "running", true)
		req := originTokenRequest("POST", "/api/issues/"+f.issueID+"/tasks/"+f.taskID+"/supplements", map[string]any{
			"client_request_id": "0198f6a0-0000-7000-8000-000000000001", "content": "also this",
		})
		var c CommentResponse
		testutil.Call(t, testHandler.CreateTaskSupplement, withURLParams(req, "id", f.issueID, "taskId", f.taskID)).
			Want(http.StatusCreated).JSON(&c)
		check("response", c, "token")
		var stored string
		dbfx.QueryRow(t, `SELECT COALESCE(actor_source, '') FROM comment WHERE id = $1`, c.ID).Scan(&stored)
		if stored != "token" {
			t.Errorf("stored actor_source = %q, want token", stored)
		}
	})

	t.Run("token edit of the attachments only", func(t *testing.T) {
		issueID := dbfx.Issue(t, "origin attachments")
		commentID := dbfx.Comment(t, issueID, "typed in the app", testutil.Cols{"actor_source": "session"})
		edit := func(build func(string, string, any) *http.Request, ids []string) CommentResponse {
			t.Helper()
			req := build("PUT", "/api/comments/"+commentID, map[string]any{"content": "typed in the app", "attachment_ids": ids})
			var c CommentResponse
			testutil.Call(t, testHandler.UpdateComment, withURLParam(req, "commentId", commentID)).Want(http.StatusOK).JSON(&c)
			return c
		}
		check("same files", edit(originTokenRequest, []string{}), "session")
		file := dbfx.Insert(t, "attachment", testutil.Cols{
			"workspace_id": testWorkspaceID, "issue_id": issueID, "uploader_type": "member", "uploader_id": testUserID,
			"filename": "a.png", "url": "https://files.example.test/a.png", "content_type": "image/png", "size_bytes": 1,
		})
		check("added by a session", edit(originSessionRequest, []string{file}), "session")
		check("removed with a token", edit(originTokenRequest, []string{}), "token")
	})

	t.Run("question answer", func(t *testing.T) {
		f := newSupplementFixture(t, "codex", "running", false)
		question := askExportQuestion(t, f)
		req := originTokenRequest("POST", "/api/comments/"+question.ID+"/question-answer", map[string]any{
			"answers": []map[string]any{{"question_id": "scope", "option_ids": []string{"filtered"}}},
		})
		var answered AnswerCommentQuestionResponse
		testutil.Call(t, testHandler.AnswerCommentQuestion, withURLParam(req, "commentId", question.ID)).
			Want(http.StatusCreated).JSON(&answered)
		check("answer", answered.Answer, "token")
	})

	t.Run("quick action", func(t *testing.T) {
		var action QuickActionResponse
		testutil.Call(t, testHandler.CreateQuickAction, newRequest(http.MethodPost, "/api/quick-actions", map[string]any{
			"name": "Origin " + workflowTestSuffix(), "prompt": "Please check.", "visibility": "public",
		})).Want(http.StatusCreated).JSON(&action)
		dbfx.Cleanup(t, `DELETE FROM quick_action WHERE id = $1`, action.ID)
		issueID := dbfx.Issue(t, "origin quick action")
		dbfx.Cleanup(t, `DELETE FROM comment WHERE issue_id = $1`, issueID)
		req := originTokenRequest("POST", "/api/issues/"+issueID+"/quick-actions/"+action.ID+"/run", nil)
		var c CommentResponse
		testutil.Call(t, testHandler.RunQuickAction, withURLParams(req, "id", issueID, "quickActionId", action.ID)).
			Want(http.StatusCreated).JSON(&c)
		check("quick action", c, "token")
	})
}
