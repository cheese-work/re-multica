package handler

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"testing"
	"time"

	"github.com/multica-ai/multica/server/internal/auth"
	"github.com/multica-ai/multica/server/internal/middleware"
	"github.com/multica-ai/multica/server/internal/testutil"
)

func TestIsolatedEgressMint(t *testing.T) {
	const repo = "https://github.com/example/alpha"
	const daemonID = "isolated-egress-fixture"

	configureManagedRepoGrantEncryption(t)
	fake := newFakeRepositoryGitHub(t, "example")
	installation := linkGitHubInstallation(t, testWorkspaceID, "example")
	installationPath := fmt.Sprintf("/app/installations/%d", installation)
	setHandlerTestWorkspaceRepos(t, []map[string]string{{"url": repo}})
	dbfx.Exec(t, `UPDATE workspace SET settings = settings || '{"agent_git_identity_mode":"bot"}'::jsonb WHERE id=$1`, testWorkspaceID)
	t.Cleanup(func() {
		dbfx.Exec(t, `UPDATE workspace SET settings = settings - 'agent_git_identity_mode' WHERE id=$1`, testWorkspaceID)
	})
	runtime := dbfx.Runtime(t, "Isolated egress runtime", testutil.Cols{"daemon_id": daemonID})
	agent := dbfx.Agent(t, "Isolated egress agent", runtime)
	task := dbfx.Task(t, agent, testutil.Cols{
		"issue_id": dbfx.Issue(t, "Isolated egress issue"), "runtime_id": runtime,
	})
	claimAndStartManagedRepoTestTask(t, agent, runtime, task)

	payload := func(profile string) map[string]any {
		return map[string]any{"task_id": task, "repo_url": repo, "purpose": "isolated-egress", "profile": profile}
	}
	request := func(t *testing.T, handler http.Handler, r *http.Request, status int, wantToken bool) {
		t.Helper()
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, withURLParam(r, "workspaceId", testWorkspaceID))
		var response daemonGitHubRepoTokenResponse
		_ = json.Unmarshal(w.Body.Bytes(), &response)
		if w.Code != status || (response.Token != "") != wantToken ||
			(wantToken && (!response.Managed || response.Repo != "alpha" || w.Header().Get("Cache-Control") != "no-store")) {
			t.Fatalf("HTTP %d, token present %t, managed %t, repo %q; want HTTP %d and token present %t",
				w.Code, response.Token != "", response.Managed, response.Repo, status, wantToken)
		}
	}
	mintHandler := http.HandlerFunc(testHandler.IssueDaemonGitHubRepoToken)
	send := func(t *testing.T, fields map[string]any, runtime string, status int, wantToken bool) {
		t.Helper()
		request(t, mintHandler, newDaemonTokenRequest(http.MethodPost, "/github/repo-token", fields, testWorkspaceID, runtime), status, wantToken)
	}

	for _, tc := range []struct {
		profile string
		want    map[string]any
	}{
		{"read", map[string]any{"metadata": "read", "contents": "read", "pull_requests": "read"}},
		{"push", map[string]any{"metadata": "read", "contents": "write"}},
		{"draft-pr", map[string]any{"metadata": "read", "contents": "read", "pull_requests": "write"}},
	} {
		t.Run(tc.profile, func(t *testing.T) {
			before := len(fake.requests)
			send(t, payload(tc.profile), daemonID, http.StatusOK, true)
			var mints []map[string]any
			for i, path := range fake.paths[before:] {
				if path == installationPath {
					t.Fatal("isolated mint asked for installation permissions")
				}
				if path == installationPath+"/access_tokens" {
					mints = append(mints, fake.requests[before+i])
				}
			}
			if len(mints) != 1 || !reflect.DeepEqual(mints[0]["repositories"], []any{"alpha"}) ||
				!reflect.DeepEqual(mints[0]["permissions"], tc.want) {
				t.Fatalf("GitHub calls = %v, want one mint for alpha with %v", mints, tc.want)
			}
		})
	}
	t.Run("excess permissions revoked", func(t *testing.T) {
		fake.permissions = map[string]string{"metadata": "read", "contents": "read", "pull_requests": "read", "workflows": "write"}
		defer func() { fake.permissions = nil }()
		before := fake.revoked
		send(t, payload("read"), daemonID, http.StatusBadGateway, false)
		if fake.revoked != before+1 {
			t.Fatal("expected revocation for the over-broad grant")
		}
	})
	t.Run("unrequested repository revoked", func(t *testing.T) {
		fake.repositoryName = "beta"
		defer func() { fake.repositoryName = "" }()
		before := fake.revoked
		send(t, payload("read"), daemonID, http.StatusBadGateway, false)
		if fake.revoked != before+1 {
			t.Fatal("expected revocation for the repository mismatch")
		}
	})
	t.Run("refuse before mint", func(t *testing.T) {
		before := len(fake.requests)
		send(t, payload("unknown"), daemonID, http.StatusBadRequest, false)
		send(t, payload("read"), "another-daemon", http.StatusForbidden, false)
		fields := payload("read")
		fields["repo_url"] = "https://github.com/example/beta"
		send(t, fields, daemonID, http.StatusForbidden, false)
		fields["repo_url"] = repo
		fields["repo_urls"] = []string{repo}
		send(t, fields, daemonID, http.StatusBadRequest, false)
		request(t, mintHandler, newRequest(http.MethodPost, "/github/repo-token", payload("push")), http.StatusForbidden, false)
		if len(fake.requests) != before {
			t.Fatal("refused requests reached GitHub")
		}
	})
	t.Run("existing read grant policy takes precedence", func(t *testing.T) {
		dbfx.Exec(t, `UPDATE workspace SET settings = settings || '{"github_read_grants":{"enabled":true,"revision":1}}'::jsonb WHERE id=$1`, testWorkspaceID)
		t.Cleanup(func() {
			dbfx.Exec(t, `UPDATE workspace SET settings = settings - 'github_read_grants' WHERE id=$1`, testWorkspaceID)
		})
		before := len(fake.requests)
		send(t, payload("push"), daemonID, http.StatusForbidden, false)
		if len(fake.requests) != before {
			t.Fatal("isolated profile bypassed workspace read grant policy")
		}
	})
	t.Run("daemon auth credentials", func(t *testing.T) {
		pat, _ := insertTestPAT(t, time.Time{})
		user, err := testHandler.Queries.GetUser(t.Context(), parseUUID(testUserID))
		if err != nil {
			t.Fatal(err)
		}
		jwt, err := testHandler.issueJWT(user, auth.SessionClientLogin)
		if err != nil {
			t.Fatal(err)
		}
		endpoint := middleware.DaemonAuth(testHandler.Queries, nil, nil)(mintHandler)
		send := func(t *testing.T, token string, fields map[string]any, status int, wantToken bool) {
			t.Helper()
			r := newRequest(http.MethodPost, "/github/repo-token", fields)
			r.Header.Set("Authorization", "Bearer "+token)
			request(t, endpoint, r, status, wantToken)
		}
		t.Run("ordinary PAT", func(t *testing.T) {
			send(t, pat, map[string]any{"task_id": task, "repo_url": repo}, http.StatusOK, true)
		})
		t.Run("isolated PAT", func(t *testing.T) {
			send(t, pat, payload("read"), http.StatusOK, true)
		})
		t.Run("isolated JWT", func(t *testing.T) {
			before := len(fake.requests)
			send(t, jwt, payload("read"), http.StatusForbidden, false)
			if len(fake.requests) != before {
				t.Fatal("JWT-authenticated request reached GitHub")
			}
		})
	})
	t.Run("ordinary mint", func(t *testing.T) {
		before := len(fake.requests)
		send(t, map[string]any{"task_id": task, "repo_url": repo}, daemonID, http.StatusOK, true)
		want := map[string]any{"metadata": "read", "contents": "write", "pull_requests": "write", "issues": "write"}
		if len(fake.requests) < before+2 || fake.paths[before] != installationPath ||
			fake.paths[before+1] != installationPath+"/access_tokens" ||
			!reflect.DeepEqual(fake.requests[before+1]["permissions"], want) {
			t.Fatalf("ordinary GitHub calls = %v, want installation lookup followed by %v", fake.requests[before:], want)
		}
	})
}
