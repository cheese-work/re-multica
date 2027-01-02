package egress

import (
	"bytes"
	"fmt"
	"io"
	"math/rand/v2"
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
	run := func(t *testing.T, dir string, args ...string) string {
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
	run(t, root, "init", "--bare", bare)
	run(t, bare, "config", "http.receivepack", "true")
	work := t.TempDir()
	run(t, work, "init")
	run(t, work, "-c", "user.name=Fixture", "-c", "user.email=fixture@example.invalid", "commit", "--allow-empty", "-m", "fixture")
	backend := &cgi.Handler{
		Path: filepath.Join(run(t, root, "--exec-path"), "git-http-backend"),
		Env:  []string{"GIT_PROJECT_ROOT=" + root, "GIT_HTTP_EXPORT_ALL=1"},
	}
	fixture := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// CGI requires a known length even when Git streams a chunked pack.
		if len(r.TransferEncoding) != 0 {
			body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 4<<20))
			if err != nil {
				http.Error(w, "invalid fixture request", http.StatusBadRequest)
				return
			}
			r.Body = io.NopCloser(bytes.NewReader(body))
			r.ContentLength = int64(len(body))
			r.TransferEncoding = nil
		}
		backend.ServeHTTP(w, r)
	}))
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
	run(t, work, "push", remote, "HEAD:"+ref)
	fetch := t.TempDir()
	run(t, fetch, "init")
	run(t, fetch, "fetch", remote, ref)
	if want, got := run(t, work, "rev-parse", "HEAD"), run(t, fetch, "rev-parse", "FETCH_HEAD"); got != want {
		t.Fatalf("fetched %s, want %s", got, want)
	}

	t.Run("gzip clone", func(t *testing.T) {
		tree := run(t, bare, "rev-parse", ref+"^{tree}")
		for i := range 40 {
			name := fmt.Sprintf("branch-%02d", i)
			commit := run(t, bare, "-c", "user.name=Fixture", "-c", "user.email=fixture@example.invalid",
				"commit-tree", tree, "-m", name)
			run(t, bare, "update-ref", "refs/heads/"+name, commit)
		}
		run(t, bare, "symbolic-ref", "HEAD", "refs/heads/branch-00")
		clone := filepath.Join(t.TempDir(), "clone")
		run(t, root, "clone", remote, clone)
		if want, got := run(t, bare, "rev-parse", "refs/heads/branch-39"), run(t, clone, "rev-parse", "refs/remotes/origin/branch-39"); got != want {
			t.Fatalf("cloned %s, want %s", got, want)
		}
	})

	t.Run("streaming push", func(t *testing.T) {
		blob := make([]byte, 3<<20)
		_, _ = rand.NewChaCha8([32]byte{}).Read(blob)
		if err := os.WriteFile(filepath.Join(work, "blob"), blob, 0o600); err != nil {
			t.Fatal(err)
		}
		run(t, work, "add", "blob")
		run(t, work, "-c", "user.name=Fixture", "-c", "user.email=fixture@example.invalid", "commit", "-m", "large fixture")
		run(t, work, "-c", "http.postBuffer=1048576", "push", remote, "HEAD:"+ref)
		if want, got := run(t, work, "rev-parse", "HEAD"), run(t, bare, "rev-parse", ref); got != want {
			t.Fatalf("pushed %s, want %s", got, want)
		}
	})
}
