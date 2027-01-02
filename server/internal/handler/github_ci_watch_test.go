package handler

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/multica-ai/multica/server/internal/auth"
	"github.com/multica-ai/multica/server/internal/middleware"
	"github.com/multica-ai/multica/server/internal/testutil"
)

func TestCIWatchToken(t *testing.T) {
	const owner = "watch-owner"
	const token = "synthetic-github-token"
	t.Setenv("GITHUB_CI_WATCH_USER_ID", testUserID)
	t.Setenv("GITHUB_CI_WATCH_OWNER", owner)
	pemBytes, _ := generateTestRSAKeyPEM(t)
	t.Setenv("GITHUB_APP_ID", "123")
	t.Setenv("GITHUB_APP_PRIVATE_KEY", string(pemBytes))
	otherWorkspace := dbfx.Workspace(t, "CI watch unrelated", "ci-watch-unrelated")
	linkGitHubInstallation(t, otherWorkspace, owner)
	linkGitHubInstallation(t, testWorkspaceID, "unrelated-owner")
	installation := linkGitHubInstallation(t, testWorkspaceID, owner)
	pat, _ := insertTestPAT(t, time.Time{})
	boundPAT, boundID := insertTestPAT(t, time.Time{})
	dbfx.Exec(t, "UPDATE personal_access_token SET workspace_id=$1 WHERE id=$2", otherWorkspace, boundID)
	taskToken, err := auth.GenerateAgentTaskToken()
	if err != nil {
		t.Fatal(err)
	}
	runtimeID := dbfx.Runtime(t, "CI watch runtime fixture")
	agentID := dbfx.Agent(t, "CI watch task fixture", runtimeID)
	taskID := dbfx.Task(t, agentID, testutil.Cols{"status": "running", "runtime_id": runtimeID})
	dbfx.Insert(t, "task_token", testutil.Cols{
		"token_hash": auth.HashToken(taskToken), "task_id": taskID, "agent_id": agentID,
		"workspace_id": testWorkspaceID, "user_id": testUserID, "expires_at": time.Now().Add(time.Hour),
	})
	daemonToken, err := auth.GenerateDaemonToken()
	if err != nil {
		t.Fatal(err)
	}
	dbfx.Insert(t, "daemon_token", testutil.Cols{
		"token_hash": auth.HashToken(daemonToken), "daemon_id": "ci-watch-test",
		"workspace_id": testWorkspaceID, "owner_id": testUserID, "expires_at": time.Now().Add(time.Hour),
	})
	var minted, revoked atomic.Int32
	var mismatch atomic.Bool
	expected := map[string]string{"actions": "read", "checks": "read", "pull_requests": "read", "metadata": "read"}
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodDelete && r.URL.Path == "/installation/token" {
			if r.Header.Get("Authorization") != "Bearer "+token {
				t.Error("revocation did not use issued token")
			}
			revoked.Add(1)
			w.WriteHeader(http.StatusNoContent)
			return
		}
		minted.Add(1)
		var payload struct {
			Permissions map[string]string `json:"permissions"`
		}
		decoder := json.NewDecoder(r.Body)
		decoder.DisallowUnknownFields()
		if r.Method != http.MethodPost || r.URL.Path != fmt.Sprintf("/app/installations/%d/access_tokens", installation) ||
			decoder.Decode(&payload) != nil || !reflect.DeepEqual(payload.Permissions, expected) {
			t.Error("unexpected installation token request")
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		if mismatch.Load() {
			payload.Permissions["actions"] = "write"
		}
		w.WriteHeader(http.StatusCreated)
		_ = json.NewEncoder(w).Encode(map[string]any{
			"token": token, "expires_at": time.Now().Add(time.Hour + time.Minute), "permissions": payload.Permissions,
			"repository_selection": "all",
		})
	}))
	t.Cleanup(upstream.Close)
	previous := githubAPIBase
	githubAPIBase = upstream.URL
	t.Cleanup(func() { githubAPIBase = previous })

	handler := middleware.DaemonAuth(testHandler.Queries, nil, nil)(http.HandlerFunc(testHandler.IssueDaemonGitHubRepoToken))
	request := func(credential, body string) *httptest.ResponseRecorder {
		r := httptest.NewRequest(http.MethodPost, "/api/daemon/workspaces/"+testWorkspaceID+"/github/repo-token", strings.NewReader(body))
		r.Header.Set("Authorization", "Bearer "+credential)
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, withURLParam(r, "workspaceId", testWorkspaceID))
		return w
	}
	const purpose = `{"purpose":"ci-watch"}`
	for _, tc := range []struct {
		name, env, value, credential string
	}{
		{"user unset", "GITHUB_CI_WATCH_USER_ID", "", pat},
		{"owner unset", "GITHUB_CI_WATCH_OWNER", "", pat},
		{"wrong user", "GITHUB_CI_WATCH_USER_ID", otherWorkspace, pat},
		{"task token", "GITHUB_CI_WATCH_USER_ID", testUserID, taskToken},
		{"daemon token", "GITHUB_CI_WATCH_USER_ID", testUserID, daemonToken},
		{"cross-workspace PAT", "GITHUB_CI_WATCH_USER_ID", testUserID, boundPAT},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv(tc.env, tc.value)
			w := request(tc.credential, purpose)
			if (w.Code != http.StatusForbidden && w.Code != http.StatusUnauthorized) || minted.Load() != 0 {
				t.Fatalf("expected refusal without mint, got HTTP %d, mints %d", w.Code, minted.Load())
			}
		})
	}
	t.Run("unexpected profile", func(t *testing.T) {
		w := request(pat, `{"purpose":"ci-watch","profile":"read"}`)
		if w.Code != http.StatusBadRequest || minted.Load() != 0 {
			t.Fatalf("expected profile refusal without mint, got HTTP %d, mints %d", w.Code, minted.Load())
		}
	})
	t.Run("permission mismatch", func(t *testing.T) {
		mismatch.Store(true)
		w := request(pat, purpose)
		if w.Code != http.StatusBadGateway || revoked.Load() != 1 || strings.Contains(w.Body.String(), token) {
			t.Fatalf("expected refused and revoked grant, got HTTP %d, revocations %d", w.Code, revoked.Load())
		}
	})
	t.Run("valid control", func(t *testing.T) {
		mismatch.Store(false)
		w := request(pat, purpose)
		var grant daemonGitHubRepoTokenResponse
		if w.Code != http.StatusOK || w.Header().Get("Cache-Control") != "no-store" ||
			json.Unmarshal(w.Body.Bytes(), &grant) != nil || grant.Token != token || grant.Owner != owner || grant.RepositorySelection != "all" {
			t.Fatalf("expected CI watcher grant with no-store, got HTTP %d", w.Code)
		}
	})
}
