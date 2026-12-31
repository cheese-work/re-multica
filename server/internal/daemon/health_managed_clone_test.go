package daemon

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/cgi"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/multica-ai/multica/server/internal/daemon/repocache"
)

// multica-ai/multica#12723: in Managed Bot mode a clean runtime — empty repo
// cache, no GitHub credentials on the host — must be able to clone and refresh
// a private repository with the workspace GitHub App token alone. Before the
// fix the cache clone ran with host credentials only and the checkout failed
// with "repo is configured but not synced".
func TestRepoCheckoutHandler_ManagedBotClonesEmptyCacheWithoutHostCredentials(t *testing.T) {
	gitPath, err := exec.LookPath("git")
	if err != nil {
		t.Skip("git not available")
	}
	isolateHostGitCredentials(t)

	const token = "ghs_clone_token_12723"
	wantAuth := "Basic " + base64.StdEncoding.EncodeToString([]byte("x-access-token:"+token))

	// A private Git remote that only accepts the GitHub App token.
	projectRoot := t.TempDir()
	servedRepo := filepath.Join(projectRoot, "acme", "demo.git")
	seed := t.TempDir()
	mustGit(t, "init", "-q", "-b", "main", seed)
	commitFile(t, seed, "README.md", "first version\n", "first")
	mustGit(t, "clone", "-q", "--bare", seed, servedRepo)
	// A filter-capable remote, like GitHub: the cache is a blob:none partial
	// clone, so checkouts fetch file contents on demand.
	mustGit(t, "-C", servedRepo, "config", "uploadpack.allowFilter", "true")
	mustGit(t, "-C", servedRepo, "config", "uploadpack.allowAnySHA1InWant", "true")
	backend := &cgi.Handler{
		Path: gitPath,
		Args: []string{"http-backend"},
		Env:  []string{"GIT_PROJECT_ROOT=" + projectRoot, "GIT_HTTP_EXPORT_ALL=1"},
	}
	var unrelatedRequests atomic.Int32
	var unauthenticated atomic.Int32
	gitSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, "/acme/other.git/") {
			unrelatedRequests.Add(1)
			if r.Header.Get("Authorization") != "" {
				t.Error("unrelated repository received credentials")
			}
			http.NotFound(w, r)
			return
		}
		if r.Header.Get("Authorization") != wantAuth {
			unauthenticated.Add(1)
			w.Header().Set("WWW-Authenticate", `Basic realm="GitHub"`)
			http.Error(w, "authentication required", http.StatusUnauthorized)
			return
		}
		backend.ServeHTTP(w, r)
	}))
	defer gitSrv.Close()
	repoURL := gitSrv.URL + "/acme/demo.git"
	projectRepoURL := strings.TrimSuffix(repoURL, ".git")
	unrelatedRepoURL := gitSrv.URL + "/acme/other.git"
	prevBase := managedGitHubRemoteBase
	managedGitHubRemoteBase = gitSrv.URL
	t.Cleanup(func() { managedGitHubRemoteBase = prevBase })

	var tokenRequests atomic.Int32
	var denyMint atomic.Bool
	var expectedTask atomic.Value
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/api/daemon/workspaces/ws-1/repos":
			_ = json.NewEncoder(w).Encode(WorkspaceReposResponse{
				WorkspaceID:  "ws-1",
				Repos:        []RepoData{{URL: repoURL}, {URL: unrelatedRepoURL}},
				ReposVersion: "v1",
				Settings:     json.RawMessage(`{"agent_git_identity_mode":"bot"}`),
			})
		case "/api/daemon/workspaces/ws-1/github/repo-token":
			var body struct {
				TaskID string `json:"task_id"`
			}
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
				t.Error("could not decode checkout credential request")
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			if want := expectedTask.Load(); body.TaskID != want {
				t.Errorf("checkout credential request task_id = %q, want %q", body.TaskID, want)
			}
			if denyMint.Load() {
				w.WriteHeader(http.StatusForbidden)
				return
			}
			if tokenRequests.Add(1) == 1 {
				http.Error(w, "temporary gateway error", http.StatusBadGateway)
				return
			}
			_ = json.NewEncoder(w).Encode(GitHubRepoTokenResponse{
				Managed:  true,
				Token:    token,
				BotLogin: "multica[bot]",
				BotEmail: "1+multica[bot]@users.noreply.github.com",
				Owner:    "acme",
				Repo:     "demo",
			})
		default:
			http.NotFound(w, r)
		}
	}))
	defer api.Close()

	cacheRoot := t.TempDir()
	d := newTestDaemonForHealth(t, api.URL)
	cache := repocache.New(cacheRoot, discardLogger())
	cache.SetPartialClone(true)
	d.repoCache = cache
	d.workspaces["ws-1"] = newWorkspaceState("ws-1", nil, "v1", nil, json.RawMessage(`{"agent_git_identity_mode":"bot"}`))

	d.workspaces["ws-1"].taskRepoURLs = map[string]struct{}{projectRepoURL: {}}

	checkout := func(taskID, url, mode string, wantStatus int) repocache.WorktreeResult {
		t.Helper()
		workDir := t.TempDir()
		expectedTask.Store(taskID)
		tokenName := "mat_" + taskID
		d.registerActiveRepoCheckoutTask(tokenName, activeRepoCheckoutTask{
			WorkspaceID:          "ws-1",
			TaskID:               taskID,
			AgentName:            "Emacs",
			WorkDir:              workDir,
			RuntimeOwnerID:       "owner-1",
			InitiatorID:          "owner-1",
			AgentGitIdentityMode: "bot",
		})
		payload, _ := json.Marshal(repoCheckoutRequest{URL: url, WorkspaceID: "ws-1", TaskID: taskID, WorkDir: workDir, CheckoutMode: mode})
		req := httptest.NewRequest(http.MethodPost, "/repo/checkout", bytes.NewReader(payload))
		req.Header.Set("Authorization", "Bearer "+tokenName)
		rec := httptest.NewRecorder()
		d.repoCheckoutHandler().ServeHTTP(rec, req)
		if rec.Code != wantStatus {
			t.Fatalf("checkout status = %d, want %d; body = %s", rec.Code, wantStatus, rec.Body.String())
		}
		if wantStatus != http.StatusOK {
			return repocache.WorktreeResult{}
		}
		var result repocache.WorktreeResult
		if err := json.Unmarshal(rec.Body.Bytes(), &result); err != nil {
			t.Fatalf("decode checkout result: %v (%s)", err, rec.Body.String())
		}
		return result
	}

	readFile := func(dir, name string) string {
		t.Helper()
		raw, err := os.ReadFile(filepath.Join(dir, name))
		if err != nil {
			t.Fatalf("read %s in checkout: %v", name, err)
		}
		return string(raw)
	}

	// Empty cache: the initial partial bare clone and the linked worktree's
	// on-demand blob fetch must both authenticate with the App token.
	first := checkout("11111111-1111-1111-1111-111111111111", projectRepoURL, "", http.StatusOK)
	if unrelatedRequests.Load() == 0 {
		t.Fatal("cold cache sync did not attempt the unrelated repository")
	}
	if first.FetchError != "" {
		t.Fatalf("unexpected fetch error on first checkout: %s", first.FetchError)
	}
	if got := readFile(first.Path, "README.md"); got != "first version\n" {
		t.Fatalf("first checkout README.md = %q", got)
	}
	if got := tokenRequests.Load(); got != 2 {
		t.Fatalf("token requests for one checkout = %d, want 2 (one retry, then clone and identity share the token)", got)
	}

	// Warm cache: the refresh fetch and the checkout of a new file version
	// authenticate too, in both the linked worktree and the isolated clone
	// (Codex) checkout modes.
	// Each mode gets a version of its own, so neither can reuse file contents
	// the other already fetched into the shared cache.
	var later []repocache.WorktreeResult
	for i, mode := range []string{"", repoCheckoutModeIsolated} {
		taskID := []string{"22222222-2222-2222-2222-222222222222", "33333333-3333-3333-3333-333333333333"}[i]
		version := []string{"second", "third"}[i]
		commitFile(t, seed, "README.md", version+" version\n", version)
		mustGit(t, "-C", seed, "push", "-q", servedRepo, "main")
		res := checkout(taskID, repoURL, mode, http.StatusOK)
		if res.FetchError != "" {
			t.Fatalf("mode %q: cache refresh fetch failed: %s", mode, res.FetchError)
		}
		if got := readFile(res.Path, "README.md"); got != version+" version\n" {
			t.Fatalf("mode %q: README.md = %q, want the new remote version", mode, got)
		}
		later = append(later, res)
	}
	if got := tokenRequests.Load(); got != 4 {
		t.Fatalf("token requests for three checkouts = %d, want 4", got)
	}

	// The token is passed per command only: it must not be written into the
	// shared cache's Git config or the checkout's.
	for _, root := range []string{cacheRoot, first.Path, later[0].Path, later[1].Path} {
		_ = filepath.Walk(root, func(path string, info os.FileInfo, err error) error {
			if err != nil || info.IsDir() || !strings.HasSuffix(path, "config") {
				return nil
			}
			raw, _ := os.ReadFile(path)
			if strings.Contains(string(raw), token) || strings.Contains(strings.ToLower(string(raw)), "extraheader") {
				t.Fatalf("managed token persisted in %s:\n%s", path, raw)
			}
			return nil
		})
	}

	previousAttempts := unauthenticated.Load()
	denyMint.Store(true)
	checkout("99999999-9999-9999-9999-999999999999", projectRepoURL, "", http.StatusBadGateway)
	if got := unauthenticated.Load(); got != previousAttempts {
		t.Fatal("refused checkout attempted to use host Git credentials")
	}
}

// isolateHostGitCredentials gives git subprocesses a host with no credential
// helpers, stored credentials, or system/global config, like a fresh container.
func isolateHostGitCredentials(t *testing.T) {
	t.Helper()
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, ".config"))
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	t.Setenv("GIT_CONFIG_GLOBAL", os.DevNull)
	t.Setenv("GIT_ASKPASS", "")
	t.Setenv("SSH_ASKPASS", "")
	t.Setenv("GIT_CONFIG_COUNT", "")
}

func commitFile(t *testing.T, repo, name, content, msg string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(repo, name), []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	mustGit(t, "-C", repo, "add", name)
	mustGit(t, "-C", repo, "-c", "user.name=T", "-c", "user.email=t@example.com", "-c", "commit.gpgsign=false", "commit", "-q", "-m", msg)
}

func mustGit(t *testing.T, args ...string) {
	t.Helper()
	if out, err := exec.Command("git", args...).CombinedOutput(); err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
}

// The identity mode a checkout runs in is the one the readiness refresh just
// loaded, not what the daemon held before it. Both directions of a switch.
func TestRepoCheckoutHandler_IdentityModeFollowsRefreshedSettings(t *testing.T) {
	const repoURL = "https://github.com/acme/private-repo"
	run := func(t *testing.T, cachedMode, serverMode string, tokenResp GitHubRepoTokenResponse) (*httptest.ResponseRecorder, *recordingRepoCache, int32) {
		t.Helper()
		var mints atomic.Int32
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			if r.URL.Path == "/api/daemon/workspaces/ws-1/repos" {
				_ = json.NewEncoder(w).Encode(WorkspaceReposResponse{
					WorkspaceID:  "ws-1",
					Repos:        []RepoData{{URL: repoURL}},
					ReposVersion: "v2",
					Settings:     json.RawMessage(`{"agent_git_identity_mode":"` + serverMode + `"}`),
				})
				return
			}
			mints.Add(1)
			_ = json.NewEncoder(w).Encode(tokenResp)
		}))
		defer server.Close()

		workDir := t.TempDir()
		cache := &recordingRepoCache{lookupPath: t.TempDir()}
		d := newTestDaemonForHealth(t, server.URL)
		d.repoCache = cache
		d.workspaces["ws-1"] = newWorkspaceState("ws-1", nil, "v1", []RepoData{{URL: repoURL}}, json.RawMessage(`{"agent_git_identity_mode":"`+cachedMode+`"}`))
		d.registerActiveRepoCheckoutTask("mat_switch", activeRepoCheckoutTask{
			WorkspaceID:          "ws-1",
			TaskID:               "task-1",
			AgentName:            "Lambda",
			WorkDir:              workDir,
			RuntimeOwnerID:       "owner-1",
			InitiatorID:          "other-user-2",
			AgentGitIdentityMode: cachedMode,
		})
		payload, _ := json.Marshal(repoCheckoutRequest{URL: repoURL, WorkspaceID: "ws-1", TaskID: "task-1", WorkDir: workDir})
		req := httptest.NewRequest(http.MethodPost, "/repo/checkout", bytes.NewReader(payload))
		req.Header.Set("Authorization", "Bearer mat_switch")
		rec := httptest.NewRecorder()
		d.repoCheckoutHandler().ServeHTTP(rec, req)
		return rec, cache, mints.Load()
	}

	t.Run("host to bot keeps the cross-user guard", func(t *testing.T) {
		rec, cache, mints := run(t, "host", "bot", GitHubRepoTokenResponse{Managed: false})
		if rec.Code != http.StatusForbidden || !strings.Contains(rec.Body.String(), "git checkout blocked") {
			t.Fatalf("status = %d, body = %q; want the 403 cross-user guard", rec.Code, rec.Body.String())
		}
		if mints != 1 || len(cache.params) != 0 {
			t.Fatalf("mints = %d, worktree calls = %d; want 1 mint and no checkout", mints, len(cache.params))
		}
	})

	t.Run("bot to host checks out with host identity", func(t *testing.T) {
		rec, cache, mints := run(t, "bot", "host", GitHubRepoTokenResponse{Managed: true, Token: "ghs_unused"})
		if rec.Code != http.StatusOK {
			t.Fatalf("status = %d, body = %q; want 200", rec.Code, rec.Body.String())
		}
		if mints != 0 {
			t.Fatalf("token mints = %d, want 0 in host mode", mints)
		}
		if len(cache.params) != 1 || cache.params[0].GitIdentity != nil {
			t.Fatalf("want one host-identity worktree, got %+v", cache.params)
		}
	})
}
