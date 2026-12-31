package daemon

import (
	"github.com/multica-ai/multica/server/pkg/protocol"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"
)

func TestCapacityCheckout(t *testing.T) {
	root := t.TempDir()
	wd := filepath.Join(root, "ws", "task", "workdir")
	repo := filepath.Join(wd, "sample")
	pushedGCRepo(t, repo)
	remote := runGitForGC(t, repo, "remote", "get-url", "origin")
	runGitForGC(t, remote, "update-server-info")
	srv := httptest.NewServer(http.FileServer(http.Dir(remote)))
	defer srv.Close()
	url := srv.URL
	runGitForGC(t, repo, "remote", "set-url", "origin", url)
	q := protocol.CheckoutProbe{WorkDir: wd, URL: url, Key: "probe"}
	check := func(want bool) {
		t.Helper()
		proof := checkoutProof(t.Context(), root, q)
		if (proof != nil && proof.RemoteVerified) != want {
			t.Fatalf("proof = %+v, want %v", proof, want)
		}
	}
	check(true)
	writeGCFile(t, filepath.Join(repo, "file"), "unfinished")
	check(false)
	runGitForGC(t, repo, "add", "file")
	runGitForGC(t, repo, "-c", "commit.gpgsign=false", "commit", "-m", "local")
	check(false)
	runGitForGC(t, repo, "remote", "set-url", "origin", remote)
	runGitForGC(t, repo, "push", "origin", "main")
	runGitForGC(t, remote, "update-server-info")
	runGitForGC(t, repo, "remote", "set-url", "origin", url)
	check(true)
	srv.Close()
	check(false)
	q.WorkDir = filepath.Join(root, "missing")
	check(false)
}
