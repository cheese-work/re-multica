package main

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/golang-jwt/jwt/v5"
	"github.com/google/uuid"
	"github.com/multica-ai/multica/server/internal/analytics"
	"github.com/multica-ai/multica/server/internal/auth"
	"github.com/multica-ai/multica/server/internal/events"
	"github.com/multica-ai/multica/server/internal/realtime"
	dbfx "github.com/multica-ai/multica/server/internal/testutil"
)

func TestRepoAddProposalUsesTaskSourceWithoutWritingRepos(t *testing.T) {
	f := dbfx.New(testPool, testWorkspaceID, testUserID)
	runtime := f.Runtime(t, "Repo proposal fixture")
	agent := f.Agent(t, "Repo proposal requester", runtime)
	issue := f.Issue(t, "Need a repository")
	comment := f.Comment(t, issue, "Please get access to the repository")
	task := f.Task(t, agent, dbfx.Cols{
		"status": "running", "runtime_id": runtime, "issue_id": issue,
		"originator_user_id": testUserID, "accountable_user_id": testUserID, "trigger_comment_id": comment,
	})
	token := mintAgentTaskToken(t, agent, task, testUserID)
	f.Cleanup(t, "DELETE FROM agent_config_proposal WHERE task_id = $1", task)
	repos := func() []byte {
		t.Helper()
		var result []byte
		if err := testPool.QueryRow(context.Background(), "SELECT repos FROM workspace WHERE id = $1", testWorkspaceID).Scan(&result); err != nil {
			t.Fatal(err)
		}
		return result
	}
	ownerSession, err := jwt.NewWithClaims(jwt.SigningMethodHS256, jwt.MapClaims{
		"sub": testUserID, "sid": uuid.NewString(), "exp": time.Now().Add(time.Hour).Unix(),
		auth.SessionClientClaim: auth.SessionClientLoginToken,
	}).SignedString(auth.JWTSecret())
	if err != nil {
		t.Fatal(err)
	}
	before := repos()
	path := "/api/workspaces/" + testWorkspaceID + "/repo-add-proposals"
	for _, mode := range []string{"off", "log"} {
		t.Run(mode, func(t *testing.T) {
			t.Setenv("MULTICA_CONFIG_WRITE_MODE", mode)
			t.Setenv("MULTICA_CONFIG_APPROVAL_GENERATION", "repo-preview-test")
			router := NewRouter(testPool, realtime.NewHub(), events.New(), analytics.NoopClient{}, nil)
			call := func(bearer string, body any) *dbfx.Response {
				req := dbfx.JSONRequest(http.MethodPost, path, body)
				req.Header.Set("Authorization", "Bearer "+bearer)
				req.Header.Set("X-Workspace-ID", testWorkspaceID)
				return dbfx.Call(t, router.ServeHTTP, req)
			}
			input := map[string]any{"url": " https://github.com/example/repo-" + mode + " ", "reason": "Required by this issue", "request_key": mode}
			call(testToken, input).Want(http.StatusForbidden)
			created := call(token, input).Want(http.StatusCreated)
			again := call(token, input).Want(http.StatusOK)
			if !bytes.Equal(created.Body.Bytes(), again.Body.Bytes()) {
				t.Fatal("retry returned a different proposal")
			}
			var view struct {
				ID       string                 `json:"id"`
				SourceID string                 `json:"source_id"`
				Status   string                 `json:"status"`
				Changes  []struct{ URL string } `json:"changes"`
			}
			if err := json.Unmarshal(created.Body.Bytes(), &view); err != nil ||
				view.Status != "pending" || view.SourceID != comment || len(view.Changes) != 1 ||
				view.Changes[0].URL != strings.TrimSpace(input["url"].(string)) {
				t.Fatal("proposal does not match the run's source and normalized repository")
			}

			var notices int
			var safe bool
			if err := testPool.QueryRow(t.Context(), `SELECT count(*), COALESCE(bool_and(recipient_id = $2 AND issue_id = $3 AND details = jsonb_build_object('proposal_id', $1::text, 'comment_id', $4::text)), false)
				FROM inbox_item WHERE type = 'config_approval_requested' AND details->>'proposal_id' = $1`, view.ID, testUserID, issue, comment).Scan(&notices, &safe); err != nil || notices != 1 || !safe {
				t.Fatalf("expected one value-free owner notice after retry, got %d, safe=%v, err=%v", notices, safe, err)
			}
			apply := dbfx.JSONRequest(http.MethodPost, "/api/workspaces/"+testWorkspaceID+"/confirmations/"+view.ID+"/apply", nil)
			apply.Header.Set("Authorization", "Bearer "+token)
			apply.Header.Set("X-Workspace-ID", testWorkspaceID)
			dbfx.Call(t, router.ServeHTTP, apply).Want(http.StatusForbidden)
			receipt := dbfx.JSONRequest(http.MethodGet, "/api/workspaces/"+testWorkspaceID+"/confirmations/"+view.ID+"/receipt", nil)
			receipt.Header.Set("Authorization", "Bearer "+token)
			receipt.Header.Set("X-Workspace-ID", testWorkspaceID)
			dbfx.Call(t, router.ServeHTTP, receipt).Want(http.StatusForbidden)
			decline := dbfx.JSONRequest(http.MethodPost, "/api/workspaces/"+testWorkspaceID+"/confirmations/"+view.ID+"/decline", nil)
			decline.Header.Set("Authorization", "Bearer "+token)
			decline.Header.Set("X-Workspace-ID", testWorkspaceID)
			dbfx.Call(t, router.ServeHTTP, decline).Want(http.StatusForbidden)
			decline.Header.Set("Authorization", "Bearer "+ownerSession)
			for range 2 {
				result := dbfx.Call(t, router.ServeHTTP, decline).Want(http.StatusOK).Map()
				if result["id"] != view.ID || result["status"] != "declined" {
					t.Fatalf("wrong decline outcome: %+v", result)
				}
			}
			var storedStatus string
			if err := testPool.QueryRow(t.Context(), "SELECT status FROM agent_config_proposal WHERE id = $1", view.ID).Scan(&storedStatus); err != nil || storedStatus != "declined" {
				t.Fatalf("decline was not recorded: %q, %v", storedStatus, err)
			}
			apply.Header.Set("Authorization", "Bearer "+ownerSession)
			dbfx.Call(t, router.ServeHTTP, apply).Want(http.StatusConflict)
			input["url"] = "https://github.com/example/other"
			call(token, input).Want(http.StatusConflict)
			mixed := map[string]any{"url": "https://github.com/example/safe", "reason": "mixed", "settings": map[string]any{}}
			call(token, mixed).Want(http.StatusBadRequest)
			remoteHelper := map[string]any{"url": "helper::project", "reason": "unsupported"}
			call(token, remoteHelper).Want(http.StatusBadRequest)
			embedded := map[string]any{"url": "https://fixture-password@example.com/repo", "reason": "unsafe"}
			if strings.Contains(call(token, embedded).Want(http.StatusBadRequest).Body.String(), "fixture-password") {
				t.Fatal("response echoed credential")
			}
		})
	}
	if !bytes.Equal(before, repos()) {
		t.Fatal("proposal creation changed the repository registry")
	}
}

func TestRepoAddProposalRetriesAfterChatGuidance(t *testing.T) {
	t.Setenv("MULTICA_CONFIG_APPROVAL_GENERATION", "repo-preview-test")
	f := dbfx.New(testPool, testWorkspaceID, testUserID)
	runtime := f.Runtime(t, "Repo proposal chat runtime")
	agent := f.Agent(t, "Repo proposal chat requester", runtime)
	chat := f.ChatSession(t, agent)
	task := uuid.NewString()
	f.Task(t, agent, dbfx.Cols{
		"id": task, "status": "running", "runtime_id": runtime, "chat_session_id": chat,
		"chat_input_task_id": task, "originator_user_id": testUserID, "accountable_user_id": testUserID,
	})
	initial := f.Insert(t, "chat_message", dbfx.Cols{
		"chat_session_id": chat, "task_id": task, "role": "user", "content": "Register the repository",
	})
	f.Cleanup(t, "DELETE FROM agent_config_proposal WHERE task_id = $1", task)
	token := mintAgentTaskToken(t, agent, task, testUserID)
	router := NewRouter(testPool, realtime.NewHub(), events.New(), analytics.NoopClient{}, nil)
	call := func(input map[string]string) *dbfx.Response {
		t.Helper()
		req := dbfx.JSONRequest(http.MethodPost, "/api/workspaces/"+testWorkspaceID+"/repo-add-proposals", input)
		req.Header.Set("Authorization", "Bearer "+token)
		req.Header.Set("X-Workspace-ID", testWorkspaceID)
		return dbfx.Call(t, router.ServeHTTP, req)
	}
	implicit := map[string]string{"url": "https://github.com/example/chat-implicit", "reason": "Needed for the chat run"}
	explicit := map[string]string{"url": "https://github.com/example/chat-explicit", "reason": "Also needed", "request_key": "repo-chat"}
	first := call(implicit).Want(http.StatusCreated).Body.Bytes()
	second := call(explicit).Want(http.StatusCreated).Body.Bytes()
	guidance := f.Insert(t, "chat_message", dbfx.Cols{
		"chat_session_id": chat, "task_id": task, "role": "user", "content": "Additional guidance",
		"created_at": dbfx.Raw("now() + interval '1 minute'"),
	})
	f.InsertNoID(t, "chat_task_supplement", dbfx.Cols{
		"chat_session_id": chat, "task_id": task, "message_id": guidance,
		"workspace_id": testWorkspaceID, "author_id": testUserID, "status": "delivered",
	}, "message_id = $1", guidance)
	for _, retry := range []struct {
		input map[string]string
		saved []byte
	}{{implicit, first}, {explicit, second}} {
		if again := call(retry.input).Want(http.StatusOK).Body.Bytes(); !bytes.Equal(again, retry.saved) {
			t.Fatalf("retry returned %s, want %s", again, retry.saved)
		}
	}
	newInput := map[string]string{"url": "https://github.com/example/chat-followup", "reason": "Needed after guidance"}
	var fresh struct {
		SourceID string `json:"source_id"`
	}
	if err := json.Unmarshal(call(newInput).Want(http.StatusCreated).Body.Bytes(), &fresh); err != nil || fresh.SourceID != guidance {
		t.Fatalf("fresh proposal bound to %q, want %q (decode error %v)", fresh.SourceID, guidance, err)
	}
	if _, err := testPool.Exec(t.Context(), "UPDATE chat_message SET task_id = gen_random_uuid() WHERE id = $1", initial); err != nil {
		t.Fatal(err)
	}
	call(implicit).Want(http.StatusConflict)
}

func TestAgentSecretResendUsesOriginalTaskRoute(t *testing.T) {
	t.Setenv("MULTICA_CONFIG_APPROVAL_GENERATION", "secret-resend-router")
	t.Setenv("MULTICA_CONFIG_WRITE_MODE", "log")
	f := dbfx.New(testPool, testWorkspaceID, testUserID)
	runtime := f.Runtime(t, "Resend router fixture")
	agent := f.Agent(t, "Resend router agent", runtime)
	issue := f.Issue(t, "Resend router issue")
	comment := f.Comment(t, issue, "Update provider credentials")
	task := f.Task(t, agent, dbfx.Cols{
		"status": "running", "runtime_id": runtime, "issue_id": issue,
		"originator_user_id": testUserID, "accountable_user_id": testUserID, "trigger_comment_id": comment,
	})
	token := mintAgentTaskToken(t, agent, task, testUserID)
	otherTask := f.Task(t, agent, dbfx.Cols{"status": "running", "runtime_id": runtime, "issue_id": issue,
		"originator_user_id": testUserID, "accountable_user_id": testUserID, "trigger_comment_id": comment})
	otherToken := mintAgentTaskToken(t, agent, otherTask, testUserID)
	id := f.Insert(t, "agent_config_proposal", dbfx.Cols{
		"workspace_id": testWorkspaceID, "target_agent_id": agent, "requester_agent_id": agent, "task_id": task,
		"source_kind": "comment", "source_id": comment, "request_key": "resend-route-test", "input_digest": "fixture",
		"before_hash": "fixture", "changes": dbfx.Raw("'{}'::jsonb"), "reason": "route test",
		"operation": "agent.model-args.resend.v1",
	})
	router := NewRouter(testPool, realtime.NewHub(), events.New(), analytics.NoopClient{}, nil)
	path := "/api/workspaces/" + testWorkspaceID + "/confirmations/" + id + "/resend"
	call := func(path, bearer string, status int) *dbfx.Response {
		t.Helper()
		req := dbfx.JSONRequest(http.MethodPost, path, map[string]any{})
		req.Header.Set("Authorization", "Bearer "+bearer)
		req.Header.Set("X-Workspace-ID", testWorkspaceID)
		return dbfx.Call(t, router.ServeHTTP, req).Want(status)
	}
	call(path, testToken, http.StatusForbidden)
	other := call(path, otherToken, http.StatusNotFound)
	missing := call(strings.Replace(path, id, uuid.NewString(), 1), otherToken, http.StatusNotFound)
	if other.Body.String() != missing.Body.String() {
		t.Fatal("another task bearer can distinguish the source proposal from a missing one")
	}
	if got := call(path, token, http.StatusBadRequest).Map()["error"]; got != "resend the original secret proposal body" {
		t.Fatalf("task bearer did not reach the resend handler: %v", got)
	}
}
