package daemon

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
)

type threadTransport func(*http.Request) (*http.Response, error)

func (f threadTransport) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestGHAuthReviewThreads(t *testing.T) {
	const app = "https://github.com/acme/app"
	const unrelated = "https://github.com/acme/unrelated"
	const otherTaskRepo = "https://github.com/acme/other-task"
	var outOfScopeAttempts atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasSuffix(r.URL.Path, "/github/repo-token") {
			http.NotFound(w, r)
			return
		}
		var req struct {
			RepoURL string `json:"repo_url"`
		}
		_ = json.NewDecoder(r.Body).Decode(&req)
		if req.RepoURL != app {
			outOfScopeAttempts.Add(1)
			http.Error(w, "outside run scope", http.StatusForbidden)
			return
		}
		_ = json.NewEncoder(w).Encode(GitHubRepoTokenResponse{Managed: true, Token: "scoped-token"})
	}))
	defer srv.Close()
	old := http.DefaultTransport
	defer func() { http.DefaultTransport = old }()
	d := New(Config{ServerBaseURL: srv.URL}, discardLogger())
	d.client = NewClient(srv.URL)
	d.workspaces["ws"] = newWorkspaceState("ws", nil, "v1", nil, json.RawMessage(`{"agent_git_identity_mode":"bot"}`))
	d.workspaces["ws"].allowedRepoURLs = map[string]struct{}{app: {}, unrelated: {}}
	d.registerTaskRepos("ws", "task", []RepoData{{URL: app}})
	d.registerTaskRepos("ws", "another-task", []RepoData{{URL: otherTaskRepo}})
	task := activeRepoCheckoutTask{WorkspaceID: "ws", TaskID: "task", AgentGitIdentityMode: "bot", RuntimeMode: "local", RuntimeOwnerID: "u", InitiatorID: "u"}
	d.registerActiveRepoCheckoutTask("run-token", task)
	handler := d.ghAuthHandler()
	for _, tc := range []struct{ name, repo, mode string }{
		{"covered", "acme/app", "bot"}, {"unknown", "", "blocked"}, {"uncovered", "other/repo", "blocked"}, {"mixed", "mixed", "blocked"},
		{"GraphQL errors", "errors", "blocked"}, {"wrong type", "wrong-type", "blocked"}, {"short result", "short", "blocked"}, {"claimed bot stays isolated after settings change", "unmanaged", "blocked"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			http.DefaultTransport = threadTransport(func(r *http.Request) (*http.Response, error) {
				if r.URL.Host != "api.github.com" {
					return old.RoundTrip(r)
				}
				if r.Header.Get("Authorization") != "Bearer scoped-token" {
					t.Fatal("wrong credential")
				}
				var query struct {
					Query     string `json:"query"`
					Variables struct {
						IDs []string `json:"ids"`
					} `json:"variables"`
				}
				_ = json.NewDecoder(r.Body).Decode(&query)
				if !strings.HasPrefix(query.Query, "query(") || !slices.Equal(query.Variables.IDs, []string{"T1", "T2"}) {
					t.Fatal("lookup must be read-only and bind requested IDs")
				}
				node := func(repo string) map[string]any {
					return map[string]any{"__typename": "PullRequestReviewThread", "pullRequest": map[string]any{"repository": map[string]any{"nameWithOwner": repo}}}
				}
				nodes := []any{node(tc.repo), node(tc.repo)}
				if tc.repo == "" {
					nodes[0] = nil
				}
				if tc.repo == "mixed" {
					nodes = []any{node("acme/app"), node("other/repo")}
				}
				if tc.repo == "wrong-type" {
					nodes[0] = map[string]any{"__typename": "Issue"}
				}
				if tc.repo == "short" {
					nodes = nodes[:1]
				}
				result := map[string]any{"data": map[string]any{"nodes": nodes}}
				if tc.repo == "errors" {
					result["errors"] = []any{map[string]any{"message": "denied"}}
				}
				b, _ := json.Marshal(result)
				return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(string(b))), Header: make(http.Header)}, nil
			})
			if tc.repo == "unmanaged" {
				d.workspaces["ws"].settings = json.RawMessage(`{"agent_git_identity_mode":"host"}`)
			}
			req := httptest.NewRequest("POST", "/repo/gh-auth", strings.NewReader(`{"review_thread_ids":["T1","T2"]}`))
			req.Header.Set("Authorization", "Bearer run-token")
			w := httptest.NewRecorder()
			handler(w, req)
			var got ghAuthResponse
			_ = json.Unmarshal(w.Body.Bytes(), &got)
			if got.Mode != tc.mode {
				t.Fatalf("mode=%s want=%s body=%s", got.Mode, tc.mode, w.Body.String())
			}
		})
	}
	if got := outOfScopeAttempts.Load(); got != 0 {
		t.Errorf("review-thread discovery attempted %d token mints outside the current run's repositories", got)
	}
	// A stale task must never receive even a cached repository token.
	d.clearActiveRepoCheckoutTask("run-token")
	req := httptest.NewRequest("POST", "/repo/gh-auth", strings.NewReader(`{"review_thread_ids":["T1"]}`))
	req.Header.Set("Authorization", "Bearer run-token")
	w := httptest.NewRecorder()
	handler(w, req)
	if w.Code == http.StatusOK {
		t.Fatalf("revoked task accepted: %s", w.Body.String())
	}
}
