package daemon

import (
	"encoding/json"
	"net/http"
	"net/http/cgi"
	"net/http/httptest"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/multica-ai/multica/server/internal/daemon/repocache"
	"github.com/multica-ai/multica/server/pkg/protocol"
)

type gitPushTestTransport func(*http.Request) (*http.Response, error)

func (f gitPushTestTransport) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestManagedGitPushRecordsAcceptedUpdates(t *testing.T) {
	isolateHostGitCredentials(t)
	runGit := func(dir string, args ...string) string {
		t.Helper()
		cmd := exec.Command("git", args...)
		cmd.Dir = dir
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	var mu sync.Mutex
	var recorded []protocol.GitHubPush
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/daemon/workspaces/ws/github/repo-token":
			_ = json.NewEncoder(w).Encode(GitHubRepoTokenResponse{
				Managed: true, Owner: "tevo-studio", Repo: "example", Token: "test-installation",
			})
		case "/api/daemon/tasks/task/github/pushes":
			mu.Lock()
			defer mu.Unlock()
			var batch []protocol.GitHubPush
			if err := json.NewDecoder(r.Body).Decode(&batch); err != nil {
				t.Error(err)
			}
			recorded = append(recorded, batch...)
			w.WriteHeader(http.StatusNoContent)
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()
	d := newTestDaemonForHealth(t, server.URL)
	d.registerActiveRepoCheckoutTask("mat_test", activeRepoCheckoutTask{WorkspaceID: "ws", TaskID: "task", IssueID: "issue"})
	t.Setenv("MULTICA_TOKEN", "mat_test")
	t.Setenv("MULTICA_TASK_ENV_FILE", "")

	root := t.TempDir()
	remote := filepath.Join(root, "tevo-studio", "example.git")
	runGit(root, "init", "-q", "--bare", remote)
	runGit(remote, "config", "http.receivepack", "true")
	git, err := exec.LookPath("git")
	if err != nil {
		t.Fatal(err)
	}
	backend := &cgi.Handler{Path: git, Args: []string{"http-backend"},
		Env: []string{"GIT_PROJECT_ROOT=" + root, "GIT_HTTP_EXPORT_ALL=1"}}
	forge := httptest.NewServer(backend)
	defer forge.Close()
	transport := gitPushTestTransport(func(r *http.Request) (*http.Response, error) {
		if user, password, ok := r.BasicAuth(); !ok || user != "x-access-token" || password != "test-installation" ||
			r.URL.Host != "github.com" {
			t.Error("push forwarded without the expected managed credential and destination")
		}
		r.URL.Scheme, r.URL.Host = "http", strings.TrimPrefix(forge.URL, "http://")
		return http.DefaultTransport.RoundTrip(r)
	})
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		d.forwardGitPush(w, r, transport)
	}))
	defer proxy.Close()

	source := t.TempDir()
	runGit(source, "init", "-q")
	runGit(source, "-c", "user.name=T", "-c", "user.email=t@example.com", "commit", "-q", "--allow-empty", "-m", "base")
	cache := repocache.New(t.TempDir(), discardLogger())
	if err := cache.Sync("ws", []repocache.RepoInfo{{URL: source}}); err != nil {
		t.Fatal(err)
	}
	worktree, err := cache.CreateWorktree(repocache.WorktreeParams{
		WorkspaceID: "ws", RepoURL: source, WorkDir: t.TempDir(), AgentName: "Test",
		TaskID: "11111111-1111-1111-1111-111111111111",
		GitIdentity: &repocache.GitIdentityConfig{
			AuthorName: "Tevo Studio", AuthorEmail: "automation@example.test",
			RemoteHTTPSURL: "https://github.com/tevo-studio/example.git", CredentialHelperURL: proxy.URL + "/repo/git-credential",
			PushProxyURL: proxy.URL + gitPushProxyPath + "tevo-studio/example.git",
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	runGit(worktree.Path, "push", "origin", "HEAD:refs/heads/work")
	first := runGit(worktree.Path, "rev-parse", "HEAD")
	runGit(worktree.Path, "commit", "-q", "--allow-empty", "-m", "next")
	runGit(worktree.Path, "push", "origin", "HEAD:refs/heads/work")
	second := runGit(worktree.Path, "rev-parse", "HEAD")

	runGit(remote, "config", "receive.denyNonFastForwards", "true")
	cmd := exec.Command("git", "push", "origin", "+"+first+":refs/heads/work")
	cmd.Dir = worktree.Path
	if err := cmd.Run(); err == nil {
		t.Fatal("expected GitHub to reject the non-fast-forward update")
	}

	mu.Lock()
	defer mu.Unlock()
	if len(recorded) != 2 || recorded[0] != (protocol.GitHubPush{
		Repo: "tevo-studio/example", Ref: "refs/heads/work", Before: protocol.GitZeroOID, Head: first,
	}) || recorded[1] != (protocol.GitHubPush{
		Repo: "tevo-studio/example", Ref: "refs/heads/work", Before: first, Head: second,
	}) {
		t.Fatalf("wrong successful ref updates: %+v", recorded)
	}
}
