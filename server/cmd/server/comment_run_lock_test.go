package main

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"testing"

	"github.com/multica-ai/multica/server/internal/auth"
)

func TestFinishedRunCommentLock(t *testing.T) {
	ctx := t.Context()
	issueID := createIssue(t, "Finished run comment lock")
	t.Cleanup(func() { authRequest(t, http.MethodDelete, "/api/issues/"+issueID, nil).Body.Close() })
	agentID := getAgentID(t)
	linked := postComment(t, issueID, "Delivered input", nil)
	unrelated := postComment(t, issueID, "Unrelated input", nil)
	deletable := postComment(t, issueID, "Other input to the active run", nil)
	var runID string
	if err := testPool.QueryRow(ctx, `
		INSERT INTO agent_task_queue (agent_id, runtime_id, issue_id, status, delivered_comment_ids)
		SELECT id, runtime_id, $2, 'running', ARRAY[$3::uuid, $4::uuid] FROM agent WHERE id = $1
		RETURNING id::text
	`, agentID, issueID, linked, deletable).Scan(&runID); err != nil {
		t.Fatal(err)
	}
	setLock := func(on bool) {
		t.Helper()
		if _, err := testPool.Exec(context.WithoutCancel(ctx), `
			UPDATE workspace SET settings = jsonb_set(COALESCE(settings, '{}'), '{lock_finished_run_comments}', to_jsonb($2::bool))
			WHERE id = $1
		`, testWorkspaceID, on); err != nil {
			t.Fatal(err)
		}
	}
	t.Cleanup(func() { setLock(false) })
	setLock(true)

	edit := func(id, content string, want int, code string) {
		t.Helper()
		assertCommentLockResponse(t, authRequest(t, http.MethodPut, "/api/comments/"+id, map[string]string{"content": content}), want, code)
	}
	edit(linked, "Edited before the run finished", http.StatusOK, "")
	assertCommentLockResponse(t, authRequest(t, http.MethodDelete, "/api/comments/"+deletable, nil), http.StatusNoContent, "")
	tx, err := testPool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	if _, err := tx.Exec(ctx, "UPDATE agent_task_queue SET status = 'completed', completed_at = now() WHERE id = $1", runID); err != nil {
		t.Fatal(err)
	}
	edit(linked, "Concurrent edit", http.StatusConflict, "comment_run_busy")
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	edit(linked, "Edited after the run finished", http.StatusConflict, "comment_run_locked")
	var saved string
	if err := testPool.QueryRow(ctx, "SELECT content FROM comment WHERE id = $1", linked).Scan(&saved); err != nil || saved != "Edited before the run finished" {
		t.Fatalf("after both refusals, comment content = %q, error = %v", saved, err)
	}
	for _, suffix := range []string{"", "/keep-replies"} {
		assertCommentLockResponse(t, authRequest(t, http.MethodDelete, "/api/comments/"+linked+suffix, nil), http.StatusConflict, "comment_run_locked")
	}
	attachmentID := createTestAttachment(t, issueID)
	if _, err := testPool.Exec(ctx, "UPDATE attachment SET comment_id = $1 WHERE id = $2", linked, attachmentID); err != nil {
		t.Fatal(err)
	}
	assertCommentLockResponse(t, authRequest(t, http.MethodDelete, "/api/attachments/"+attachmentID, nil), http.StatusConflict, "comment_run_locked")
	assertCommentLockResponse(t, authRequest(t, http.MethodPut, "/api/comments/"+linked, map[string]any{
		"content": saved, "attachment_ids": []string{},
	}), http.StatusConflict, "comment_run_locked")
	for _, route := range []string{"/timeline", "/comments"} {
		var rows []struct {
			ID     string `json:"id"`
			Locked bool   `json:"run_locked"`
		}
		readJSON(t, authRequest(t, http.MethodGet, "/api/issues/"+issueID+route, nil), &rows)
		got := make(map[string]bool)
		for _, row := range rows {
			got[row.ID] = row.Locked
		}
		if !got[linked] || got[unrelated] {
			t.Errorf("%s lock flags = %v, want only %s locked", route, got, linked)
		}
	}
	edit(unrelated, "Edited without a run", http.StatusOK, "")
	assertCommentLockResponse(t, authRequest(t, http.MethodDelete, "/api/comments/"+unrelated, nil), http.StatusNoContent, "")
	setLock(false)
	edit(linked, "Edited after turning the switch off", http.StatusOK, "")
	response := authRequest(t, http.MethodDelete, "/api/comments/"+linked, nil)
	response.Body.Close()
	if response.StatusCode != http.StatusNoContent {
		t.Fatalf("delete with lock off: HTTP %d", response.StatusCode)
	}
}

func assertCommentLockResponse(t *testing.T, response *http.Response, status int, code string) {
	t.Helper()
	defer response.Body.Close()
	body, err := io.ReadAll(response.Body)
	if err != nil {
		t.Fatal(err)
	}
	var result struct {
		Code string `json:"code"`
	}
	if code != "" {
		if err := json.Unmarshal(body, &result); err != nil {
			t.Fatal(err)
		}
	}
	if response.StatusCode != status || (code != "" && result.Code != code) {
		t.Fatalf("%s %s: got HTTP %d %s, want %d %s", response.Request.Method, response.Request.URL.Path, response.StatusCode, body, status, code)
	}
}

func TestFinishedRunCommentLockActors(t *testing.T) {
	ctx := t.Context()
	memberID := createWorkspaceMember(t, "run-lock")
	var email string
	if err := testPool.QueryRow(ctx, `SELECT email FROM "user" WHERE id = $1`, memberID).Scan(&email); err != nil {
		t.Fatal(err)
	}
	memberJWT, err := generateTestJWT(memberID, email, "Comment member")
	if err != nil {
		t.Fatal(err)
	}
	issueID := createIssue(t, "Finished run comment lock actors")
	t.Cleanup(func() { authRequest(t, http.MethodDelete, "/api/issues/"+issueID, nil).Body.Close() })
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := testPool.Exec(context.WithoutCancel(ctx), sql, args...); err != nil {
			t.Fatal(err)
		}
	}
	exec("UPDATE member SET role = 'member' WHERE user_id = $1 AND workspace_id = $2", memberID, testWorkspaceID)
	memberComment := postComment(t, issueID, "Input that started a run", nil)
	exec("UPDATE comment SET author_id = $1 WHERE id = $2", memberID, memberComment)
	agentID := getAgentID(t)
	agentComment := postCommentAsAgent(t, issueID, "Agent output", agentID, nil)
	supplementComment := postComment(t, issueID, "Delivered supplement", nil)
	var completedRun string
	if err := testPool.QueryRow(ctx, `
		INSERT INTO agent_task_queue (agent_id, runtime_id, issue_id, status, trigger_comment_id)
		SELECT id, runtime_id, $2, 'failed', $3 FROM agent WHERE id = $1
		RETURNING id::text
	`, agentID, issueID, memberComment).Scan(&completedRun); err != nil {
		t.Fatal(err)
	}
	exec("UPDATE comment SET posting_task_id = $1 WHERE id = $2", completedRun, agentComment)
	exec(`INSERT INTO task_supplement (task_id, workspace_id, issue_id, comment_id, author_id, client_request_id, status, delivered_at)
		VALUES ($1, $2, $3, $4, $5, gen_random_uuid(), 'delivered', now())`, completedRun, testWorkspaceID, issueID, supplementComment, testUserID)
	exec("UPDATE workspace SET settings = jsonb_set(COALESCE(settings, '{}'), '{lock_finished_run_comments}', 'true') WHERE id = $1", testWorkspaceID)
	t.Cleanup(func() {
		exec("UPDATE workspace SET settings = settings - 'lock_finished_run_comments' WHERE id = $1", testWorkspaceID)
	})

	for _, actor := range []struct{ name, token, commentID string }{
		{"member", memberJWT, memberComment},
		{"personal token", mintScopedPATDirect(t, memberID, []string{auth.PATScopeFull}, testWorkspaceID), memberComment},
		{"agent", mintAgentTaskToken(t, agentID, ensureAgentTask(t, agentID), testUserID), agentComment},
	} {
		t.Run(actor.name, func(t *testing.T) {
			for _, method := range []string{http.MethodPut, http.MethodDelete} {
				req, err := http.NewRequestWithContext(t.Context(), method, testServer.URL+"/api/comments/"+actor.commentID, bytes.NewBufferString(`{"content":"correction"}`))
				if err != nil {
					t.Fatal(err)
				}
				req.Header.Set("Authorization", "Bearer "+actor.token)
				req.Header.Set("X-Workspace-ID", testWorkspaceID)
				req.Header.Set("Content-Type", "application/json")
				resp, err := testServer.Client().Do(req)
				if err != nil {
					t.Fatal(err)
				}
				assertCommentLockResponse(t, resp, http.StatusConflict, "comment_run_locked")
			}
		})
	}
	exec("UPDATE agent_task_queue SET status = 'cancelled', completed_at = now() WHERE id = $1", completedRun)
	assertCommentLockResponse(t, authRequest(t, http.MethodDelete, "/api/comments/"+supplementComment, nil), http.StatusConflict, "comment_run_locked")
	// Whole-issue deletion remains available with the switch enabled.
	assertCommentLockResponse(t, authRequest(t, http.MethodDelete, "/api/issues/"+issueID, nil), http.StatusNoContent, "")
}
