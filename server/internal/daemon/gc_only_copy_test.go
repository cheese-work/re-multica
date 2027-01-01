package daemon

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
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
		{"unpushed", branch, false},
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
				if tc.name == "origin-advanced" {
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
