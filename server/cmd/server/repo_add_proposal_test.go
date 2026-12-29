package main

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/multica-ai/multica/server/internal/analytics"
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
				SourceID string                 `json:"source_id"`
				Status   string                 `json:"status"`
				Changes  []struct{ URL string } `json:"changes"`
			}
			if err := json.Unmarshal(created.Body.Bytes(), &view); err != nil ||
				view.Status != "pending" || view.SourceID != comment || len(view.Changes) != 1 ||
				view.Changes[0].URL != strings.TrimSpace(input["url"].(string)) {
				t.Fatal("proposal does not match the run's source and normalized repository")
			}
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
