package daemon

import (
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"
	"testing/synctest"
	"time"

	"github.com/multica-ai/multica/server/pkg/protocol"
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
	t.Run("heartbeats", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			d := new(Daemon)
			d.cfg.WorkspacesRoot = root
			q := q
			q.TaskID = "waiting"
			d.verifyCheckout("runtime", q)
			for beat := 1; beat <= 8; beat++ {
				time.Sleep(15 * time.Second)
				if got := d.checkoutReports().For("runtime"); got.Proof == nil || got.Proof.Key != q.Key {
					t.Fatalf("heartbeat %d lost the waiting checkout proof: %+v", beat, got)
				}
				d.verifyCheckout("runtime", q)
			}
			next := q
			next.TaskID, next.Key = "next", "next-proof"
			invalid := next
			invalid.WorkDir = filepath.Join(root, "missing")
			d.verifyCheckout("runtime", invalid)
			if got := d.checkoutReports().For("runtime"); got.Proof == nil || got.Proof.Key != q.Key {
				t.Fatalf("failed probe displaced the held proof: %+v", got)
			}
			d.verifyCheckout("runtime", next)
			if got := d.checkoutReports().For("runtime"); got.Proof == nil || got.Proof.Key != next.Key {
				t.Fatalf("verified next checkout did not replace the held proof: %+v", got)
			}
			invalid.TaskID = next.TaskID
			d.verifyCheckout("runtime", invalid)
			if got := d.checkoutReports().For("runtime"); got.Proof != nil {
				t.Fatalf("failed recheck retained a proof for the same task: %+v", got)
			}
		})
	})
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

func TestCapacityCheckoutLinked(t *testing.T) {
	for _, kind := range []string{"stash", "other branch", "detached commit", "sibling worktree"} {
		t.Run(kind, func(t *testing.T) {
			root := t.TempDir()
			main := filepath.Join(root, "main")
			pushedGCRepo(t, main)
			remote := runGitForGC(t, main, "remote", "get-url", "origin")
			runGitForGC(t, remote, "update-server-info")
			srv := httptest.NewServer(http.FileServer(http.Dir(remote)))
			defer srv.Close()
			runGitForGC(t, main, "remote", "set-url", "origin", srv.URL)
			wd := filepath.Join(root, "ws", "task", "workdir")
			repo := filepath.Join(wd, "sample")
			runGitForGC(t, main, "worktree", "add", "-b", "topic", repo)
			runGitForGC(t, main, "switch", "--detach")
			runGitForGC(t, repo, "switch", "main")
			q := protocol.CheckoutProbe{WorkDir: wd, URL: srv.URL, Key: "test"}
			if got := checkoutProof(t.Context(), root, q); got == nil || !got.RemoteVerified {
				t.Fatal("clean linked checkout rejected")
			}
			if kind == "sibling worktree" {
				sibling := filepath.Join(root, "sibling")
				runGitForGC(t, main, "worktree", "add", "-b", "sibling", sibling)
				writeGCFile(t, filepath.Join(sibling, "README.md"), "pending")
				runGitForGC(t, sibling, "-c", "commit.gpgsign=false", "commit", "-am", "private")
				if got := checkoutProof(t.Context(), root, q); got == nil || !got.RemoteVerified {
					t.Fatalf("clean linked checkout blocked by sibling worktree: %+v", got)
				}
				return
			}
			if kind == "stash" {
				writeGCFile(t, filepath.Join(repo, "README.md"), "pending")
				runGitForGC(t, repo, "stash", "push")
			} else {
				if kind == "other branch" {
					runGitForGC(t, repo, "switch", "topic")
				} else {
					runGitForGC(t, repo, "switch", "--detach")
				}
				writeGCFile(t, filepath.Join(repo, "README.md"), "pending")
				runGitForGC(t, repo, "-c", "commit.gpgsign=false", "commit", "-am", "private")
				runGitForGC(t, repo, "switch", "main")
			}
			if got := checkoutProof(t.Context(), root, q); got != nil {
				t.Fatalf("local work accepted: %+v", got)
			}
		})
	}
}

func TestCapacityCheckoutReports(t *testing.T) {
	d := new(Daemon)
	d.verifyCheckout("first", protocol.CheckoutProbe{TaskID: "dirty"})
	d.verifyCheckout("second", protocol.CheckoutProbe{TaskID: "other"})
	reports := d.checkoutReports()
	if reports.For("first").After != "dirty" || reports.For("first").Proof != nil || reports.For("second").After != "other" {
		t.Fatalf("runtime cursors lost: %v", reports)
	}
}

func TestCapacityCheckoutPreservesPendingProof(t *testing.T) {
	d := new(Daemon)
	proof := &protocol.CheckoutProof{Key: "verified"}
	d.checkoutReady.Store("first", &checkoutObservation{CheckoutProgress: protocol.CheckoutProgress{After: "verified", Proof: proof}, since: time.Now()})

	next := protocol.CheckoutProbe{TaskID: "newer"}
	d.verifyCheckout("first", next)
	if got := d.checkoutReports().For("first"); got.After != "verified" || got.Proof != proof {
		t.Fatalf("newer probe displaced pending proof: %+v", got)
	}

	d.verifyCheckout("second", next)
	if got := d.checkoutReports().For("second"); got.After != "newer" {
		t.Fatalf("pending proof blocked a different runtime: %+v", got)
	}

	// Once the proof expires, its cursor remains and the next probe may advance it.
	d.checkoutReady.Store("first", &checkoutObservation{CheckoutProgress: protocol.CheckoutProgress{After: "verified"}})
	d.verifyCheckout("first", next)
	if got := d.checkoutReports().For("first"); got.After != "newer" || got.Proof != nil {
		t.Fatalf("probe failed to advance after proof expiration: %+v", got)
	}
}
