package handler

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/multica-ai/multica/server/internal/middleware"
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
