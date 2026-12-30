package handler

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/multica-ai/multica/server/internal/service"
)

// fakeRepositoryGitHub answers the token endpoint the way GitHub does: the
// granted permissions and repositories echo the request unless a test says
// otherwise.
type fakeRepositoryGitHub struct {
	mu             sync.Mutex
	requests       []map[string]any
	paths          []string
	revoked        int
	revokeStatus   int
	readCommit     string
	mintStarted    chan struct{}
	mintRelease    chan struct{}
	status         int
	permissions    map[string]string
	repositoryName string
}

const fakeRepositoryToken = "fake-repository-token"

func newFakeRepositoryGitHub(t *testing.T, owner string) *fakeRepositoryGitHub {
	t.Helper()
	fake := &fakeRepositoryGitHub{status: http.StatusCreated}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fake.mu.Lock()
		defer fake.mu.Unlock()
		if r.Method == http.MethodDelete && r.URL.Path == "/installation/token" {
			if fake.revokeStatus != 0 {
				w.WriteHeader(fake.revokeStatus)
				return
			}
			fake.revoked++
			w.WriteHeader(http.StatusNoContent)
			return
		}
		if fake.readCommit != "" && r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/commits/"+fake.readCommit) {
			if fake.revoked != 0 || r.Header.Get("Authorization") != "Bearer "+fakeRepositoryToken {
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			w.WriteHeader(http.StatusOK)
			return
		}
		if fake.mintStarted != nil && r.Method == http.MethodPost {
			close(fake.mintStarted)
			<-fake.mintRelease
		}
		raw, _ := io.ReadAll(r.Body)
		var body map[string]any
		_ = json.Unmarshal(raw, &body)
		fake.requests = append(fake.requests, body)
		fake.paths = append(fake.paths, r.URL.Path)
		if fake.status != http.StatusCreated {
			w.WriteHeader(fake.status)
			fmt.Fprint(w, `{"message":"There is at least one repository that does not exist or is not accessible to the parent installation."}`)
			return
		}
		permissions := any(body["permissions"])
		if fake.permissions != nil {
			permissions = fake.permissions
		}
		repositories := []map[string]any{}
		names, _ := body["repositories"].([]any)
		for _, name := range names {
			if fake.repositoryName != "" {
				name = fake.repositoryName
			}
			repositories = append(repositories, map[string]any{"name": name, "owner": map[string]any{"login": owner, "id": 12345, "type": "Organization"}})
		}
		w.WriteHeader(http.StatusCreated)
		_ = json.NewEncoder(w).Encode(map[string]any{
			"token": fakeRepositoryToken, "expires_at": "2030-01-02T03:04:05Z",
			"permissions": permissions, "repositories": repositories,
		})
	}))
	t.Cleanup(server.Close)
	previous := githubAPIBase
	githubAPIBase = server.URL
	t.Cleanup(func() { githubAPIBase = previous })
	pemBytes, _ := generateTestRSAKeyPEM(t)
	t.Setenv("GITHUB_APP_ID", "11111")
	t.Setenv("GITHUB_APP_PRIVATE_KEY", string(pemBytes))
	return fake
}

func linkGitHubInstallation(t *testing.T, workspaceID, login string) int64 {
	t.Helper()
	id := time.Now().UnixNano()
	if _, err := testPool.Exec(context.Background(), `
		INSERT INTO github_installation (workspace_id, installation_id, account_login, account_type)
		VALUES ($1, $2, $3, 'Organization')`, workspaceID, id, login); err != nil {
		t.Fatalf("link installation: %v", err)
	}
	t.Cleanup(func() {
		testPool.Exec(context.Background(), `DELETE FROM github_installation WHERE installation_id = $1`, id)
	})
	return id
}

func installRepositoryPlugin(t *testing.T, scopes []string) (string, string) {
	t.Helper()
	installationID := installPluginForAction(t, scopes)
	token, err := testHandler.PluginService.IssueInstallToken(context.Background(), parseUUID(installationID))
	if err != nil {
		t.Fatalf("issue install token: %v", err)
	}
	t.Cleanup(func() {
		testPool.Exec(context.Background(), `DELETE FROM activity_log WHERE action = $1 AND actor_id = $2`,
			pluginRepositoryTokenAction, installationID)
	})
	return installationID, token
}

func requestRepositoryToken(t *testing.T, bearer string, body any) *httptest.ResponseRecorder {
	t.Helper()
	recorder := httptest.NewRecorder()
	testHandler.IssuePluginRepositoryToken(recorder,
		callbackRequest(bearer, http.MethodPost, "/v1/github/repository-token", body, nil))
	return recorder
}

func repositoryTokenAudits(t *testing.T, installationID string) []string {
	t.Helper()
	rows, err := testPool.Query(context.Background(),
		`SELECT details::text FROM activity_log WHERE action = $1 AND actor_id = $2 AND workspace_id = $3`,
		pluginRepositoryTokenAction, installationID, testWorkspaceID)
	if err != nil {
		t.Fatalf("read audit: %v", err)
	}
	defer rows.Close()
	var audits []string
	for rows.Next() {
		var details string
		if err := rows.Scan(&details); err != nil {
			t.Fatalf("scan audit: %v", err)
		}
		audits = append(audits, details)
	}
	return audits
}

func repositoryBody(owner string, repos ...string) map[string]any {
	return map[string]any{"owner": owner, "repositories": repos}
}

func TestPluginRepositoryTokenIsReadOnlyNarrowedAndAudited(t *testing.T) {
	fake := newFakeRepositoryGitHub(t, "Acme")
	installationID, token := installRepositoryPlugin(t, []string{"repositories:read"})
	githubID := linkGitHubInstallation(t, testWorkspaceID, "Acme")

	recorder := requestRepositoryToken(t, token, repositoryBody("acme", "one", "Two", "two"))
	if recorder.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", recorder.Code, recorder.Body.String())
	}
	if got, want := strings.TrimSpace(recorder.Body.String()),
		`{"token":"`+fakeRepositoryToken+`","expires_at":"2030-01-02T03:04:05Z"}`; got != want {
		t.Fatalf("body = %s, want %s", got, want)
	}
	if got := recorder.Header().Get("Cache-Control"); got != "no-store" {
		t.Fatalf("Cache-Control = %q", got)
	}

	if len(fake.requests) != 1 || fake.paths[0] != fmt.Sprintf("/app/installations/%d/access_tokens", githubID) {
		t.Fatalf("github calls = %v", fake.paths)
	}
	sent, _ := json.Marshal(fake.requests[0])
	const wantSent = `{"permissions":{"contents":"read","metadata":"read","pull_requests":"read"},"repositories":["one","two"]}`
	if string(sent) != wantSent {
		t.Fatalf("sent %s, want %s", sent, wantSent)
	}

	audits := repositoryTokenAudits(t, installationID)
	if len(audits) != 1 {
		t.Fatalf("audits = %v", audits)
	}
	for _, want := range []string{installationID, fmt.Sprint(githubID), `"owner": "acme"`, `"repository_count": 2`} {
		if !strings.Contains(audits[0], want) {
			t.Fatalf("audit %s lacks %s", audits[0], want)
		}
	}
	if strings.Contains(audits[0], fakeRepositoryToken) {
		t.Fatal("audit holds the token")
	}
}

// The set sent to GitHub is fixed. A change that asks for anything above read,
// or for one more permission, fails here.
func TestPluginRepositoryTokenNeverRequestsWrite(t *testing.T) {
	want := map[string]string{"contents": "read", "pull_requests": "read", "metadata": "read"}
	if len(pluginRepositoryTokenPermissions) != len(want) {
		t.Fatalf("permissions = %v", pluginRepositoryTokenPermissions)
	}
	for name, level := range pluginRepositoryTokenPermissions {
		if level != "read" || want[name] != "read" {
			t.Fatalf("permission %s:%s is wider than the read-only set", name, level)
		}
	}
}

func TestPluginRepositoryTokenRefusesWiderPermissions(t *testing.T) {
	for name, permissions := range map[string]map[string]string{
		"write level":      {"contents": "write", "pull_requests": "read", "metadata": "read"},
		"extra permission": {"contents": "read", "pull_requests": "read", "metadata": "read", "issues": "read"},
		"none reported":    {},
	} {
		t.Run(name, func(t *testing.T) {
			fake := newFakeRepositoryGitHub(t, "acme")
			fake.permissions = permissions
			installationID, token := installRepositoryPlugin(t, []string{"repositories:read"})
			linkGitHubInstallation(t, testWorkspaceID, "acme")

			recorder := requestRepositoryToken(t, token, repositoryBody("acme", "one"))
			if recorder.Code != http.StatusBadGateway || strings.Contains(recorder.Body.String(), fakeRepositoryToken) {
				t.Fatalf("status=%d body=%s", recorder.Code, recorder.Body.String())
			}
			if fake.revoked != 1 {
				t.Fatalf("revoked = %d, want the refused token revoked", fake.revoked)
			}
			if audits := repositoryTokenAudits(t, installationID); len(audits) != 0 {
				t.Fatalf("audits = %v", audits)
			}
		})
	}
}

func TestPluginRepositoryTokenAcceptsOnlyAnInstallToken(t *testing.T) {
	fake := newFakeRepositoryGitHub(t, "acme")
	withCallbackTokens(t)
	installationID, _ := installRepositoryPlugin(t, []string{"repositories:read"})
	linkGitHubInstallation(t, testWorkspaceID, "acme")
	body := repositoryBody("acme", "one")

	session := httptest.NewRecorder()
	testHandler.IssuePluginRepositoryToken(session,
		pluginActionRequest(http.MethodPost, "/v1/github/repository-token", installationID, body, nil))
	refused := map[string]*httptest.ResponseRecorder{"session": session}
	for name, actor := range map[string]service.HookActor{
		"member callback": {Type: "member", ID: parseUUID(testUserID)},
		"plugin callback": {Type: "plugin", ID: parseUUID(installationID)},
	} {
		refused[name] = requestRepositoryToken(t, issueCallbackToken(t, installationID, actor), body)
	}
	for name, recorder := range refused {
		if recorder.Code != http.StatusForbidden || !strings.Contains(recorder.Body.String(), "install_token_required") {
			t.Errorf("%s: status=%d body=%s", name, recorder.Code, recorder.Body.String())
		}
	}
	if len(fake.requests) != 0 {
		t.Fatalf("github was called %d times", len(fake.requests))
	}
}

func TestPluginRepositoryTokenNeedsAnEnabledScopedInstallation(t *testing.T) {
	fake := newFakeRepositoryGitHub(t, "acme")
	linkGitHubInstallation(t, testWorkspaceID, "acme")
	body := repositoryBody("acme", "one")

	_, unscoped := installRepositoryPlugin(t, []string{"issues:read"})
	if recorder := requestRepositoryToken(t, unscoped, body); recorder.Code != http.StatusForbidden {
		t.Fatalf("unscoped: status=%d body=%s", recorder.Code, recorder.Body.String())
	}

	installationID, token := installRepositoryPlugin(t, []string{"repositories:read"})
	if _, err := testPool.Exec(context.Background(),
		`UPDATE plugin_installation SET enabled = false WHERE id = $1`, installationID); err != nil {
		t.Fatal(err)
	}
	if recorder := requestRepositoryToken(t, token, body); recorder.Code != http.StatusForbidden {
		t.Fatalf("disabled: status=%d body=%s", recorder.Code, recorder.Body.String())
	}
	if recorder := requestRepositoryToken(t, "mpi_unknown", body); recorder.Code != http.StatusForbidden {
		t.Fatalf("unknown token: status=%d body=%s", recorder.Code, recorder.Body.String())
	}
	if len(fake.requests) != 0 {
		t.Fatalf("github was called %d times", len(fake.requests))
	}
}

// An owner linked elsewhere, an owner linked nowhere and a repository the App
// cannot read all read the same, and name nothing.
func TestPluginRepositoryTokenRefusalNamesNothing(t *testing.T) {
	fake := newFakeRepositoryGitHub(t, "acme")
	installationID, token := installRepositoryPlugin(t, []string{"repositories:read"})
	var otherWorkspace string
	if err := testPool.QueryRow(context.Background(),
		`INSERT INTO workspace (name, slug) VALUES ('other', $1) RETURNING id`,
		fmt.Sprintf("plugin-repo-%d", time.Now().UnixNano())).Scan(&otherWorkspace); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		testPool.Exec(context.Background(), `DELETE FROM workspace WHERE id = $1`, otherWorkspace)
	})
	linkGitHubInstallation(t, otherWorkspace, "elsewhere")
	linkGitHubInstallation(t, testWorkspaceID, "acme")

	unlinked := requestRepositoryToken(t, token, repositoryBody("elsewhere", "secret-repo"))
	if len(fake.requests) != 0 {
		t.Fatal("another workspace's installation was used")
	}
	fake.status = http.StatusUnprocessableEntity
	unreadable := requestRepositoryToken(t, token, repositoryBody("acme", "one", "secret-repo"))

	messages := map[string]bool{}
	for name, recorder := range map[string]*httptest.ResponseRecorder{"unlinked": unlinked, "unreadable": unreadable} {
		var problem struct{ Code, Detail string }
		_ = json.Unmarshal(recorder.Body.Bytes(), &problem)
		if recorder.Code != http.StatusForbidden || problem.Code != "repositories_not_accessible" {
			t.Errorf("%s: status=%d body=%s", name, recorder.Code, recorder.Body.String())
		}
		for _, leak := range []string{"secret-repo", "elsewhere", "does not exist"} {
			if strings.Contains(recorder.Body.String(), leak) {
				t.Errorf("%s leaks %q: %s", name, leak, recorder.Body.String())
			}
		}
		messages[problem.Detail] = true
	}
	if len(messages) != 1 {
		t.Fatalf("refusals differ: %v", messages)
	}
	if audits := repositoryTokenAudits(t, installationID); len(audits) != 0 {
		t.Fatalf("audits = %v", audits)
	}
}

func TestPluginRepositoryTokenRefusesBadRequests(t *testing.T) {
	fake := newFakeRepositoryGitHub(t, "acme")
	_, token := installRepositoryPlugin(t, []string{"repositories:read"})
	linkGitHubInstallation(t, testWorkspaceID, "acme")
	many := make([]string, 501)
	for i := range many {
		many[i] = fmt.Sprintf("repo-%d", i)
	}
	for name, body := range map[string]any{
		// An empty list would make GitHub grant every repository.
		"no repositories":   repositoryBody("acme"),
		"no owner":          repositoryBody("", "one"),
		"owner in the name": repositoryBody("acme", "acme/one"),
		"dot name":          repositoryBody("acme", ".."),
		"asks permissions":  map[string]any{"owner": "acme", "repositories": []string{"one"}, "permissions": map[string]string{"contents": "write"}},
	} {
		if recorder := requestRepositoryToken(t, token, body); recorder.Code != http.StatusBadRequest {
			t.Errorf("%s: status=%d body=%s", name, recorder.Code, recorder.Body.String())
		}
	}
	recorder := requestRepositoryToken(t, token, repositoryBody("acme", many...))
	if recorder.Code != http.StatusBadRequest || !strings.Contains(recorder.Body.String(), "too_many_repositories") ||
		!strings.Contains(recorder.Body.String(), "500") {
		t.Fatalf("over limit: status=%d body=%s", recorder.Code, recorder.Body.String())
	}
	if len(fake.requests) != 0 {
		t.Fatalf("github was called %d times", len(fake.requests))
	}
	if recorder := requestRepositoryToken(t, token, repositoryBody("acme", many[:500]...)); recorder.Code != http.StatusOK {
		t.Fatalf("at limit: status=%d body=%s", recorder.Code, recorder.Body.String())
	}
}
