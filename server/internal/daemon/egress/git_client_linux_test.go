package egress

import (
	"io"
	"net/http"
	"net/http/cgi"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestGitClientThroughAdditionalRoutes(t *testing.T) {
	t.Setenv("GIT_CONFIG_GLOBAL", os.DevNull)
	t.Setenv("GIT_CONFIG_SYSTEM", os.DevNull)
	t.Setenv("GIT_TERMINAL_PROMPT", "0")
	gitPath, err := exec.LookPath("git")
	if err != nil {
		t.Skip("requires Git")
	}
	run := func(dir string, args ...string) string {
		t.Helper()
		cmd := exec.Command(gitPath, args...)
		cmd.Dir = dir
		output, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, output)
		}
		return strings.TrimSpace(string(output))
	}
	root := t.TempDir()
	bare := filepath.Join(root, "owner", "canary.git")
	run(root, "init", "--bare", bare)
	run(bare, "config", "http.receivepack", "true")
	work := t.TempDir()
	run(work, "init")
	run(work, "-c", "user.name=Fixture", "-c", "user.email=fixture@example.invalid", "commit", "--allow-empty", "-m", "fixture")
	fixture := httptest.NewServer(&cgi.Handler{
		Path: filepath.Join(run(root, "--exec-path"), "git-http-backend"),
		Env:  []string{"GIT_PROJECT_ROOT=" + root, "GIT_HTTP_EXPORT_ALL=1"},
	})
	defer fixture.Close()
	fixtureURL, err := url.Parse(fixture.URL)
	if err != nil {
		t.Fatal(err)
	}
	transport := routeTransport(func(r *http.Request) (*http.Response, error) {
		if r.URL.Host == "multica.example" {
			return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(
				`{"managed":true,"owner":"owner","repo":"canary","token":"fixture"}`,
			))}, nil
		}
		rewritten := r.Clone(r.Context())
		rewritten.URL.Scheme, rewritten.URL.Host, rewritten.Host = fixtureURL.Scheme, fixtureURL.Host, fixtureURL.Host
		return http.DefaultTransport.RoundTrip(rewritten)
	})
	broker := httptest.NewServer(additionalRoutes(Identity{TaskID: "task", WorkspaceID: "workspace"}, Routes{
		Origin: "https://multica.example", DaemonCredential: "fixture",
		Repos: map[string]Repo{"owner/canary": {WriteVerified: true, DefaultBranch: "main"}},
	}, transport, http.NotFoundHandler()))
	defer broker.Close()

	remote := broker.URL + "/git/owner/canary.git"
	ref := "refs/heads/rc-isolated/task/fixture"
	run(work, "push", remote, "HEAD:"+ref)
	fetch := t.TempDir()
	run(fetch, "init")
	run(fetch, "fetch", remote, ref)
	if want, got := run(work, "rev-parse", "HEAD"), run(fetch, "rev-parse", "FETCH_HEAD"); got != want {
		t.Fatalf("fetched %s, want %s", got, want)
	}
}
