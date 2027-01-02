package daemon

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"log/slog"
	"math/rand"
	"net/http"
	"net/http/cgi"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/multica-ai/multica/server/internal/daemon/execenv"
)

func TestGCCheckoutHistoryReachabilityStdin(t *testing.T) {
	required := strings.Repeat("a", 40)
	firstRetained := strings.Repeat("b", 40)
	secondRetained := strings.Repeat("c", 40)
	run := func(input string, _ ...string) (string, error) {
		for _, line := range strings.Split(input, "\n") {
			if strings.HasPrefix(line, "--") {
				t.Fatalf("older Git rejects rev-list stdin option %q", line)
			}
		}
		want := required + "\n^" + firstRetained + "\n^" + secondRetained + "\n"
		if input != want {
			t.Fatalf("rev-list stdin = %q, want %q", input, want)
		}
		return "0", nil
	}
	if got := checkoutHistoryReachability(run, []string{required}, []string{firstRetained, secondRetained}); got != checkoutStatePushedUnmerged {
		t.Fatalf("reachability = %v, want %v", got, checkoutStatePushedUnmerged)
	}
}

func useLiveGCOrigin(t *testing.T, checkout string) {
	t.Helper()
	origin := runGitForGC(t, checkout, "remote", "get-url", "origin")
	gitDir := runGitForGC(t, origin, "rev-parse", "--absolute-git-dir")
	runGitForGC(t, checkout, "remote", "set-url", "origin", serveGCOrigin(t, gitDir))
}

func serveGCOrigin(t *testing.T, origin string) string {
	t.Helper()
	runGitForGC(t, origin, "update-server-info")
	server := httptest.NewServer(http.FileServer(http.Dir(origin)))
	t.Cleanup(server.Close)
	return server.URL
}

func TestGCKeepsOnlyCopy(t *testing.T) {
	const commit = "git -c commit.gpgsign=false commit -q --allow-empty -m only"
	const branch = "git switch -qc work && " + commit
	// Exercise ref namespaces through actual checkout removal. Include both
	// unpublished history and refs whose commits are advertised by origin.
	cases := []struct {
		name, script string
		remove       bool
	}{
		{"clean", ":", true},
		{"origin-offline", ":", false},
		{"origin-advanced", ":", true},
		{"pulled-then-origin-advanced", "git pull -q --ff-only", true},
		{"unpushed", branch, false},
		{"local-tag-on-published-commit", "git tag keep HEAD", false},
		{"moved-tracking-ref", "git update-ref refs/remotes/origin/other HEAD", false},
		{"local-pull-tracking-ref", branch + " && git pull -q --ff-only . HEAD:refs/remotes/origin/local && git switch -q main && git branch -qD work && git reflog expire --expire=now HEAD && git update-ref -d ORIG_HEAD", false},
		{"stash", "echo work >>README.md && git stash -q", false},
		{"light-tag", branch + " && git tag keep && git switch -q main && git branch -qD work", false},
		{"annotated-tag", branch + " && git -c tag.gpgsign=false tag -am keep keep && git switch -q main && git branch -qD work && git reflog expire --expire=now HEAD", false},
		{"non-commit-ref", "git tag blob HEAD:README.md", false},
		{"other-ref", branch + " && git update-ref refs/backup/keep HEAD && git switch -q main && git branch -qD work && git reflog expire --expire=now HEAD", false},
		{"notes-ref", "git notes add -m unpublished HEAD", false},
		{"replace-ref", `git replace HEAD "$(git commit-tree HEAD^{tree} -p HEAD -m replacement)"`, false},
		{"detached-reflog", "git switch -q --detach && " + commit + " && git switch -q main", false},
		{"reset-reflog", commit + " && git reset -q --hard origin/main && git update-ref -d ORIG_HEAD", false},
		{"orig-head", `git update-ref ORIG_HEAD "$(git commit-tree HEAD^{tree} -p HEAD -m only)"`, false},
		{"other-worktree-safe", `git worktree add -q --detach "$1/../spare" HEAD`, true},
		{"other-worktree-reflog", `git worktree add -q --detach "$1/../spare" HEAD && git -C "$1/../spare" -c commit.gpgsign=false commit -q --allow-empty -m only && git -C "$1/../spare" reset -q --hard origin/main && git -C "$1/../spare" update-ref -d ORIG_HEAD`, false},
		{"stale-tracking-ref-only", branch + ` && git push -q origin work && git switch -q main && git branch -qD work && git reflog expire --expire=now HEAD && git -C "$1" update-ref -d refs/heads/work`, false},
		{"non-origin-ref-only", branch + " && git remote add backup ../backup.git && git update-ref refs/remotes/backup/rescue HEAD && git switch -q main && git branch -qD work && git reflog expire --expire=now HEAD", false},
		{"non-origin-ref-covered-by-origin", "git remote add upstream ../upstream.git && git update-ref refs/remotes/upstream/main HEAD", true},
		{"deleted-branch-reflog", branch + " && git switch -q main && git branch -qD work", false},
		{"deleted-same-name", branch + ` && git push -q origin work && git -C "$1" update-ref -d refs/heads/work`, false},
		{"rewritten-same-name", branch + ` && git push -q origin work && git -C "$1" update-ref refs/heads/work refs/heads/main`, false},
		{"deleted-other-name", branch + ` && git push -q origin work:pr && git -C "$1" update-ref -d refs/heads/pr`, false},
		{"rewritten-other-name", branch + ` && git push -q origin work:pr && git -C "$1" update-ref refs/heads/pr refs/heads/main`, false},
		{"tag-behind-pushed-other-name", branch + " && git tag keep && git reset -q --hard HEAD~1 && git -c commit.gpgsign=false commit -q --allow-empty -m pushed && git push -q origin work:pr", false},
		{"pushed", branch + " && git push -q origin work", true},
		{"detached-pr-head", branch + ` && git push -q origin work:refs/pull/1/head && git switch -q --detach && git branch -qD work`, true},
		{"pr-head", branch + ` && git push -q origin work:refs/pull/1/head && git switch -q main && git branch -qD work`, true},
		{"published-tag", branch + " && git -c tag.gpgsign=false tag -am keep keep && git push -q origin keep && git switch -q main && git branch -qD work", true},
	}
	for _, mode := range []string{"quota", "ttl", "linked"} {
		for _, tc := range cases {
			if mode == "ttl" && (tc.name == "pushed" || tc.name == "detached-pr-head") {
				continue
			}
			if mode == "linked" && tc.name != "light-tag" && tc.name != "stash" && tc.name != "detached-reflog" && tc.name != "clean" {
				continue
			}
			t.Run(mode+"/"+tc.name, func(t *testing.T) {
				t.Parallel()
				d := newGCTestDaemon(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
					w.Header().Set("Content-Type", "application/json")
					fmt.Fprintf(w, `{"issues":[{"id":"issue1","found":true,"status":"in_progress","category":"started","updated_at":%q}]}`, time.Now().UTC().Format(time.RFC3339))
				}))
				d.cfg.GCTTL = 24 * time.Hour
				d.cfg.GCUnchangedCheckoutTTL = 24 * time.Hour
				idle := time.Hour
				if mode == "ttl" {
					idle = 25 * time.Hour
				}
				task := createTaskDir(t, d.cfg.WorkspacesRoot, "ws1", "task1", &execenv.GCMeta{
					Kind: execenv.GCKindIssue, IssueID: "issue1", WorkspaceID: "ws1", TaskID: "task1", CompletedAt: time.Now().Add(-idle),
				})
				checkout := filepath.Join(task, "workdir", "repo")
				origin := filepath.Join(t.TempDir(), "origin.git")
				seed := createGCGitRepo(t)
				runGitForGC(t, "", "clone", "--bare", seed, origin)
				if mode == "linked" {
					shared := filepath.Join(t.TempDir(), "shared.git")
					cloneGCBareRepo(t, origin, shared)
					runGitForGC(t, shared, "worktree", "add", "-B", "main", checkout, "origin/main")
				} else {
					runGitForGC(t, "", "clone", origin, checkout)
				}
				if tc.name == "pulled-then-origin-advanced" {
					runGitForGC(t, seed, "commit", "--allow-empty", "-m", "published before pull")
					runGitForGC(t, seed, "push", origin, "main")
				}
				cmd := exec.Command("sh", "-ec", tc.script, "fixture", origin)
				cmd.Dir = checkout
				cmd.Env = append(os.Environ(), "GIT_CONFIG_COUNT=4",
					"GIT_CONFIG_KEY_0=author.name", "GIT_CONFIG_VALUE_0=Test",
					"GIT_CONFIG_KEY_1=author.email", "GIT_CONFIG_VALUE_1=test@example.com",
					"GIT_CONFIG_KEY_2=committer.name", "GIT_CONFIG_VALUE_2=Test",
					"GIT_CONFIG_KEY_3=committer.email", "GIT_CONFIG_VALUE_3=test@example.com")
				if out, err := cmd.CombinedOutput(); err != nil {
					t.Fatalf("setup: %v: %s", err, out)
				}
				if tc.name == "origin-advanced" || tc.name == "pulled-then-origin-advanced" {
					runGitForGC(t, seed, "commit", "--allow-empty", "-m", "new origin tip")
					runGitForGC(t, seed, "push", origin, "main")
				}
				if tc.name == "origin-offline" {
					offline := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
						http.Error(w, "temporarily unavailable", http.StatusServiceUnavailable)
					}))
					t.Cleanup(offline.Close)
					runGitForGC(t, checkout, "remote", "set-url", "origin", offline.URL)
				} else {
					useLiveGCOrigin(t, checkout)
				}
				wantRemove := tc.remove || mode == "linked" && (tc.name == "light-tag" || tc.name == "stash")
				opts := ManualGCOptions{HasMaxBytes: mode != "ttl", MaxBytes: 1, DryRun: true}
				report := d.RunManualGC(t.Context(), opts)
				planned := false
				for _, item := range report.Items {
					planned = planned || item.Path == checkout && item.Action == "remove_checkout"
				}
				if planned != wantRemove {
					t.Errorf("dry-run removal = %v, want %v", planned, wantRemove)
				}
				opts.DryRun = false
				d.RunManualGC(t.Context(), opts)
				_, err := os.Stat(checkout)
				if (wantRemove && !os.IsNotExist(err)) || (!wantRemove && err != nil) {
					t.Fatalf("checkout stat = %v, want removal %v", err, wantRemove)
				}
			})
		}
	}
}

type gcOriginResponseMeter struct {
	http.ResponseWriter
	bytes *atomic.Int64
}

func (w gcOriginResponseMeter) Write(body []byte) (int, error) {
	n, err := w.ResponseWriter.Write(body)
	w.bytes.Add(int64(n))
	return n, err
}

func TestGCBloblessCheckoutMovedOrigin(t *testing.T) {
	t.Run("filtered", func(t *testing.T) { testGCBloblessCheckoutPass(t, true) })
	t.Run("shared-fetch", func(t *testing.T) { testGCBloblessCheckoutPass(t, false) })
}

func testGCBloblessCheckoutPass(t *testing.T, requireFilter bool) {
	seed := createGCGitRepo(t)
	root := t.TempDir()
	origin := filepath.Join(root, "origin.git")
	// This blob exists in checkout history but is absent from its object store.
	historicalBlob := runGitForGC(t, seed, "rev-parse", "HEAD:README.md")
	if err := os.WriteFile(filepath.Join(seed, "README.md"), []byte("current contents\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	runGitForGC(t, seed, "commit", "-am", "replace historical blob")
	runGitForGC(t, "", "clone", "--bare", seed, origin)
	runGitForGC(t, origin, "config", "uploadpack.allowFilter", "true")
	git, err := exec.LookPath("git")
	if err != nil {
		t.Fatal(err)
	}
	var proving atomic.Bool
	var downloads, transferred atomic.Int64
	backend := &cgi.Handler{Path: git, Args: []string{"http-backend"}, Env: []string{"GIT_PROJECT_ROOT=" + root, "GIT_HTTP_EXPORT_ALL=1"}}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasPrefix(r.URL.Path, "/origin.git/") {
			http.NotFound(w, r)
			return
		}
		if proving.Load() {
			if r.Method == http.MethodPost {
				body, err := io.ReadAll(r.Body)
				if err != nil {
					http.Error(w, "read request", http.StatusInternalServerError)
					return
				}
				r.Body = io.NopCloser(strings.NewReader(string(body)))
				if strings.Contains(string(body), "want ") {
					downloads.Add(1)
					if requireFilter && !strings.Contains(string(body), "filter tree:0") {
						http.Error(w, "proof must request commits only", http.StatusBadRequest)
						return
					}
				}
			}
			w = gcOriginResponseMeter{ResponseWriter: w, bytes: &transferred}
		}
		backend.ServeHTTP(w, r)
	}))
	defer server.Close()
	d := newGCTestDaemon(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprintf(w, `{"issues":[{"id":"issue1","found":true,"status":"in_progress","category":"started","updated_at":%q}]}`, time.Now().UTC().Format(time.RFC3339))
	}))
	d.cfg.GCTTL = 24 * time.Hour
	d.cfg.GCUnchangedCheckoutTTL = 24 * time.Hour
	task := createTaskDir(t, d.cfg.WorkspacesRoot, "ws1", "task1", &execenv.GCMeta{
		Kind: execenv.GCKindIssue, IssueID: "issue1", WorkspaceID: "ws1", TaskID: "task1", CompletedAt: time.Now().Add(-25 * time.Hour),
	})
	checkouts := []string{filepath.Join(task, "workdir", "repo1"), filepath.Join(task, "workdir", "repo2")}
	for _, checkout := range checkouts {
		runGitForGC(t, "", "clone", "--filter=blob:none", server.URL+"/origin.git", checkout)
		if got := runGitForGC(t, checkout, "config", "remote.origin.partialclonefilter"); got != "blob:none" {
			t.Fatalf("filter = %q", got)
		}
		if got := runGitForGC(t, checkout, "rev-list", "--objects", "--all", "--missing=print"); !strings.Contains(got, "?"+historicalBlob) {
			t.Fatalf("historical blob %s is present in the checkout", historicalBlob)
		}
	}
	payload := make([]byte, 256<<10)
	_, _ = rand.New(rand.NewSource(1)).Read(payload)
	if err := os.WriteFile(filepath.Join(seed, "new.bin"), payload, 0o600); err != nil {
		t.Fatal(err)
	}
	runGitForGC(t, seed, "add", "new.bin")
	runGitForGC(t, seed, "commit", "-m", "origin moved")
	runGitForGC(t, seed, "push", origin, "main")
	proving.Store(true)
	start := time.Now()
	report := d.RunManualGC(t.Context(), ManualGCOptions{DryRun: true, HasMaxBytes: true, MaxBytes: 0})
	t.Logf("proof pass %.3f seconds, %d HTTP response bytes, %d fetches", time.Since(start).Seconds(), transferred.Load(), downloads.Load())
	for _, checkout := range checkouts {
		planned := false
		for _, item := range report.Items {
			planned = planned || item.Path == checkout && item.Action == "remove_checkout"
		}
		if !planned {
			t.Errorf("blobless checkout with moved origin was retained: %s", checkout)
		}
	}
	if got := downloads.Load(); got != 1 {
		t.Errorf("downloads = %d, want 1", got)
	}
}

func TestGCInheritedRefsRequireMatchingAttachedCache(t *testing.T) {
	seed := createGCGitRepo(t)
	runGitForGC(t, seed, "switch", "-c", "old")
	runGitForGC(t, seed, "commit", "--allow-empty", "-m", "retired history")
	runGitForGC(t, seed, "tag", "old")
	runGitForGC(t, seed, "switch", "main")
	origin := filepath.Join(t.TempDir(), "origin.git")
	runGitForGC(t, "", "clone", "--bare", seed, origin)
	url := serveGCOrigin(t, origin)
	d := newGCTestDaemon(t, http.NewServeMux())
	const ws = "ws1"
	d.workspaces[ws] = &workspaceState{workspaceID: ws, allowedRepoURLs: map[string]struct{}{url: {}}}
	cache := d.repoCache.BarePath(ws, url)
	if err := os.MkdirAll(filepath.Dir(cache), 0o700); err != nil {
		t.Fatal(err)
	}
	cloneGCBareRepo(t, origin, cache)
	checkout := filepath.Join(d.cfg.WorkspacesRoot, ws, "task1", "workdir", "repo")
	runGitForGC(t, "", "clone", origin, checkout)
	runGitForGC(t, checkout, "remote", "set-url", "origin", url)
	runGitForGC(t, checkout, "config", "multica.checkout-mode", "isolated")
	runGitForGC(t, origin, "update-ref", "-d", "refs/heads/old")
	runGitForGC(t, origin, "update-ref", "-d", "refs/tags/old")
	runGitForGC(t, origin, "update-server-info")
	pass := newGCOriginPass(d)
	defer pass.close()
	ctx := context.WithValue(t.Context(), gcOriginPassKey{}, pass)
	verify := func() checkoutGitState { return verifyCheckoutGitState(ctx, checkout, checkout) }
	if got := verify(); !got.isCleanAndPushed() {
		t.Fatalf("matching inherited refs: %v", got)
	}
	old := runGitForGC(t, checkout, "rev-parse", "refs/tags/old")
	runGitForGC(t, checkout, "update-ref", "refs/remotes/origin/old", "HEAD")
	if got := verify(); got != checkoutStateUnpushed {
		t.Fatalf("moved tracking ref: %v", got)
	}
	runGitForGC(t, checkout, "update-ref", "refs/remotes/origin/old", "refs/tags/old")
	runGitForGC(t, checkout, "tag", "-f", "old", "HEAD")
	if got := verify(); got != checkoutStateUnpushed {
		t.Fatalf("moved tag: %v", got)
	}
	runGitForGC(t, checkout, "tag", "-f", "old", old)
	d.workspaces[ws].allowedRepoURLs = nil
	if got := verify(); got.isCleanAndPushed() {
		t.Fatalf("detached cache protected expired ref: %v", got)
	}
}

func TestGCWarnsOnMajorityProofFailure(t *testing.T) {
	var log bytes.Buffer
	pass := newGCOriginPass(&Daemon{logger: slog.New(slog.NewTextHandler(&log, nil))})
	pass.record("safe", checkoutStateUnchanged, "")
	pass.record("first", checkoutStateUnknown, "origin fetch failed")
	pass.warn()
	if log.Len() != 0 {
		t.Fatalf("half failed: %s", log.String())
	}
	pass.record("second", checkoutStateUnknown, "origin fetch failed")
	pass.warn()
	if got := log.String(); !strings.Contains(got, "proof failed for most checkouts") ||
		!strings.Contains(got, "failed=2") || !strings.Contains(got, "origin fetch failed") {
		t.Fatalf("missing warning and reason: %s", got)
	}
}

// The published-history proof reads only the fetched origin snapshot.
func TestGCProvesPublishedHistoryFromOriginSnapshot(t *testing.T) {
	git, err := exec.LookPath("git")
	if err != nil {
		t.Fatal(err)
	}
	// Leaves a commit in the HEAD reflog and on another local branch.
	localCommit := func(t *testing.T, checkout string) string {
		runGitForGC(t, checkout, "commit", "--allow-empty", "-m", "local")
		oid := runGitForGC(t, checkout, "rev-parse", "HEAD")
		runGitForGC(t, checkout, "branch", "keep")
		runGitForGC(t, checkout, "reset", "--hard", "origin/main")
		return oid
	}
	cases := []struct {
		name   string
		linked bool
		setup  func(t *testing.T, checkout string)
		want   checkoutGitState
	}{
		{"partial clone with published commits", false, func(*testing.T, string) {}, checkoutStateUnchanged},
		{"partial clone with local commit", false, func(t *testing.T, checkout string) { localCommit(t, checkout) }, checkoutStateUnpushed},
		{"linked worktree with published commits", true, func(*testing.T, string) {}, checkoutStateUnchanged},
		{"linked worktree with local commit on another branch", true, func(t *testing.T, checkout string) { localCommit(t, checkout) }, checkoutStateUnpushed},
		{"linked worktree with an additional object directory", true, func(t *testing.T, checkout string) {
			oid := localCommit(t, checkout)
			objects := filepath.Join(runGitForGC(t, checkout, "rev-parse", "--path-format=absolute", "--git-common-dir"), "objects")
			extra := t.TempDir()
			if err := os.Mkdir(filepath.Join(extra, oid[:2]), 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.Rename(filepath.Join(objects, oid[:2], oid[2:]), filepath.Join(extra, oid[:2], oid[2:])); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(objects, "info", "alternates"), []byte(extra+"\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			runGitForGC(t, checkout, "cat-file", "-e", oid)
		}, checkoutStateUnpushed},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			seed, root := createGCGitRepo(t), t.TempDir()
			origin := filepath.Join(root, "origin.git")
			runGitForGC(t, "", "clone", "--bare", seed, origin)
			runGitForGC(t, origin, "config", "uploadpack.allowFilter", "true")
			server := httptest.NewServer(&cgi.Handler{Path: git, Args: []string{"http-backend"}, Env: []string{"GIT_PROJECT_ROOT=" + root, "GIT_HTTP_EXPORT_ALL=1"}})
			t.Cleanup(server.Close)
			url, checkout := server.URL+"/origin.git", filepath.Join(t.TempDir(), "repo")
			if tc.linked {
				shared := filepath.Join(t.TempDir(), "shared.git")
				cloneGCBareRepo(t, url, shared)
				runGitForGC(t, shared, "worktree", "add", "-B", "main", checkout, "origin/main")
			} else {
				runGitForGC(t, "", "clone", "--filter=blob:none", url, checkout)
			}
			tc.setup(t, checkout)
			runGitForGC(t, seed, "commit", "--allow-empty", "-m", "origin moved")
			runGitForGC(t, seed, "push", origin, "main")

			pass := newGCOriginPass(nil)
			defer pass.close()
			ctx := context.WithValue(t.Context(), gcOriginPassKey{}, pass)
			if got := verifyCheckoutGitState(ctx, checkout, checkout); got != tc.want {
				t.Errorf("state = %v, want %v", got, tc.want)
			}
			for _, snapshot := range pass.origins {
				if !snapshot.fetched {
					t.Error("history was not checked against the fetched snapshot")
				}
			}
		})
	}
}
