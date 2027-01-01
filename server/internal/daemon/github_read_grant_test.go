package daemon

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"

	"github.com/multica-ai/multica/server/internal/daemon/repocache"
	"strings"
	"sync/atomic"
	"testing"
)

func TestGitHubReadGrantDaemonRoutes(t *testing.T) {
	const repoA = "https://github.com/example/alpha"
	const repoB = "https://github.com/example/beta"
	var mode, mints atomic.Int32
	var expired atomic.Bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, "/fake-github/") {
			if expired.Load() || r.Header.Get("Authorization") != "Bearer fixture-alpha" ||
				r.Method != http.MethodGet || r.URL.Path != "/fake-github/example/alpha" {
				w.WriteHeader(http.StatusForbidden)
				return
			}
			w.WriteHeader(http.StatusOK)
			return
		}
		if strings.HasSuffix(r.URL.Path, "/github/repo-read/graphql") {
			var body map[string]any
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil || body["read_grant"] != true || body["task_id"] != "task-a" || body["repo_url"] != repoA {
				t.Error("quota check lost read grant scope")
			}
			w.Header().Set("Retry-After", "90")
			w.WriteHeader(http.StatusTooManyRequests)
			return
		}
		if !strings.HasSuffix(r.URL.Path, "/github/repo-token") {
			http.NotFound(w, r)
			return
		}
		var body struct {
			ReadGrant bool   `json:"read_grant"`
			RepoURL   string `json:"repo_url"`
			TaskID    string `json:"task_id"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Error(err)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		mints.Add(1)
		if !body.ReadGrant {
			fmt.Fprint(w, `{"managed":true,"token":"fixture-legacy","owner":"example","repo":"alpha"}`)
			return
		}
		if body.TaskID != "task-a" || body.RepoURL != repoA {
			w.WriteHeader(http.StatusForbidden)
			return
		}
		switch got := mode.Load(); got {
		case 404, 405, 500:
			w.WriteHeader(int(got))
		case 1:
			fmt.Fprint(w, `{"managed":true,"token":"fixture-legacy","owner":"example","repo":"alpha"}`)
		case 2:
			fmt.Fprint(w, `{"managed":true,"read_grant":true,"token":"fixture-wrong-repo","owner":"example","repo":"beta"}`)
		default:
			fmt.Fprint(w, `{"managed":true,"read_grant":true,"token":"fixture-alpha","owner":"example","repo":"alpha"}`)
		}
	}))
	t.Cleanup(srv.Close)

	root := t.TempDir()
	workdir := filepath.Join(root, "workdir")
	if err := os.Mkdir(workdir, 0o700); err != nil {
		t.Fatal(err)
	}
	d := New(Config{ServerBaseURL: srv.URL, HealthPort: 19514}, discardLogger())
	d.repoCache = repocache.New(filepath.Join(root, "cache"), discardLogger())
	d.client = NewClient(srv.URL)
	d.workspaces["ws"] = newWorkspaceState("ws", nil, "", nil, json.RawMessage(
		`{"agent_git_identity_mode":"bot","github_read_grants":{"revision":1,"enabled":true}}`))
	active := activeRepoCheckoutTask{
		WorkspaceID: "ws", TaskID: "task-a", RuntimeMode: "local", RuntimeOwnerID: "owner", InitiatorID: "owner", WorkDir: workdir,
	}
	d.registerActiveRepoCheckoutTask("task-a-bearer", active)
	call := func(handler http.HandlerFunc, body string) *httptest.ResponseRecorder {
		r := httptest.NewRequest(http.MethodPost, "/", strings.NewReader(body))
		r.Header.Set("Authorization", "Bearer task-a-bearer")
		w := httptest.NewRecorder()
		handler(w, r)
		return w
	}
	gh := func(repo, operation string) *httptest.ResponseRecorder {
		return call(d.ghAuthHandler(), fmt.Sprintf(`{"repo_url":%q,"operation_kind":%q,"task_id":"task-b"}`, repo, operation))
	}
	assertDenied := func(t *testing.T, w *httptest.ResponseRecorder) {
		t.Helper()
		if w.Code != http.StatusForbidden || strings.Contains(w.Body.String(), "fixture-") {
			t.Errorf("HTTP %d, want 403 with no fixture token", w.Code)
		}
	}

	t.Run("quota refusal before mint", func(t *testing.T) {
		before := mints.Load()
		w := call(d.ghAuthHandler(), fmt.Sprintf(`{"repo_url":%q,"read_bucket":"graphql"}`, repoA))
		if w.Code != http.StatusTooManyRequests || w.Header().Get("Retry-After") != "90" || mints.Load() != before {
			t.Fatalf("status %d, mints %d", w.Code, mints.Load()-before)
		}
	})
	t.Run("missing quota route before mint", func(t *testing.T) {
		before := mints.Load()
		assertDenied(t, call(d.ghAuthHandler(), fmt.Sprintf(`{"repo_url":%q,"read_bucket":"core"}`, repoA)))
		if mints.Load() != before {
			t.Fatal("mint after missing quota route")
		}
	})
	t.Run("host and other repository", func(t *testing.T) {
		assertDenied(t, gh(repoA, "host_only"))
		assertDenied(t, gh(repoB, "repo"))
		assertDenied(t, call(d.packageRunTokenHandler(), fmt.Sprintf(`{"repo_url":%q}`, repoA)))
	})
	t.Run("checkout checks grant before cache", func(t *testing.T) {
		before := mints.Load()
		w := call(d.repoCheckoutHandler(), fmt.Sprintf(`{"url":%q,"workspace_id":"ws","task_id":"task-a","workdir":%q}`, repoB, workdir))
		assertDenied(t, w)
		if mints.Load() != before+1 {
			t.Fatal("checkout did not verify the grant")
		}
	})
	t.Run("authorized read", func(t *testing.T) {
		w := gh(repoA, "repo")
		var auth ghAuthResponse
		if err := json.Unmarshal(w.Body.Bytes(), &auth); err != nil || w.Code != http.StatusOK || auth.Token != "fixture-alpha" {
			t.Fatalf("authorized read: HTTP %d, want the scoped fixture token", w.Code)
		}
		for _, tc := range []struct {
			method, repo string
			expired      bool
			want         int
		}{
			{http.MethodGet, "alpha", false, http.StatusOK},
			{http.MethodPut, "alpha", false, http.StatusForbidden},
			{http.MethodGet, "beta", false, http.StatusForbidden},
			{http.MethodPut, "beta", false, http.StatusForbidden},
			{http.MethodGet, "alpha", true, http.StatusForbidden},
		} {
			expired.Store(tc.expired)
			req, err := http.NewRequestWithContext(t.Context(), tc.method, srv.URL+"/fake-github/example/"+tc.repo, nil)
			if err != nil {
				t.Fatal(err)
			}
			req.Header.Set("Authorization", "Bearer "+auth.Token)
			res, err := srv.Client().Do(req)
			if err != nil {
				t.Fatal(err)
			}
			res.Body.Close()
			if res.StatusCode != tc.want {
				t.Errorf("fake GitHub %s %s expired=%v: HTTP %d, want %d", tc.method, tc.repo, tc.expired, res.StatusCode, tc.want)
			}
		}
		expired.Store(false)
	})
	for _, status := range []int32{404, 405, 500, 1, 2} {
		t.Run(fmt.Sprint(status), func(t *testing.T) {
			mode.Store(status)
			defer mode.Store(0)
			assertDenied(t, gh(repoA, "repo"))
		})
	}
	t.Run("git helper", func(t *testing.T) {
		w := call(d.gitCredentialHandler(), "protocol=https\nhost=github.com\npath=example/alpha\n")
		if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), "fixture-alpha") {
			t.Errorf("authorized git helper: HTTP %d, want the scoped fixture token", w.Code)
		}
		assertDenied(t, call(d.gitCredentialHandler(), "protocol=https\nhost=github.com\npath=example/beta\n"))
	})
	t.Run("static fallback", func(t *testing.T) {
		before := mints.Load()
		token, _ := d.resolveTaskManagedGitHubToken(t.Context(), Task{
			ID: active.TaskID, WorkspaceID: active.WorkspaceID, Repos: []RepoData{{URL: repoA}},
		})
		if token != "" || mints.Load() != before {
			t.Fatal("scoped spawn attempted to resolve a static credential")
		}
	})
	t.Run("finished task cannot mint", func(t *testing.T) {
		before := mints.Load()
		d.clearActiveRepoCheckoutTask("task-a-bearer")
		w := gh(repoA, "repo")
		if w.Code != http.StatusUnauthorized || mints.Load() != before {
			t.Errorf("finished task: HTTP %d, want 401 and no mint", w.Code)
		}
	})
}
