package daemon

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestManagedTevoCommitReceiptHooks(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git unavailable")
	}
	root := t.TempDir()
	git := func(args ...string) string {
		t.Helper()
		cmd := exec.CommandContext(t.Context(), "git", args...)
		cmd.Dir = root
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v: %s", args, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	git("init", "-b", "main")
	git("config", "user.name", "Tevo Studio")
	git("config", "user.email", "automation@tevo-studio.invalid")
	git("config", "commit.gpgsign", "false")
	git("commit", "--allow-empty", "-m", "Initial")
	initial := git("rev-parse", "HEAD")
	receipts := make(chan map[string]any, 8)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/daemon/workspaces/test-workspace/github/commit-receipts" || r.Header.Get("Authorization") != "Bearer daemon-token" {
			http.Error(w, "unexpected receipt request", http.StatusForbidden)
			return
		}
		var receipt map[string]any
		if err := json.NewDecoder(r.Body).Decode(&receipt); err != nil {
			http.Error(w, "invalid receipt", http.StatusBadRequest)
			return
		}
		receipts <- receipt
		w.WriteHeader(http.StatusNoContent)
	}))
	t.Cleanup(server.Close)
	d := New(Config{WorkspacesRoot: root}, discardLogger())
	d.client = NewClient(server.URL)
	d.client.token = "daemon-token"
	d.registerActiveRepoCheckoutTask("test-token", activeRepoCheckoutTask{WorkspaceID: "test-workspace", TaskID: "test-task", WorkDir: root, AgentGitIdentityMode: "bot"})
	const repo = "https://github.com/tevo-studio/fixture"
	if err := d.registerCommitReceiptCheckout(t.Context(), "test-token", root, repo); err != nil {
		t.Fatal(err)
	}
	report := func(t *testing.T, path, sha string, expected bool, sources ...string) {
		t.Helper()
		fields := map[string]any{"path": path, "sha": sha}
		if t.Name() == "TestManagedTevoCommitReceiptHooks/rebase_hook" {
			fields["sources"] = sources
		}
		payload, err := json.Marshal(fields)
		if err != nil {
			t.Fatal(err)
		}
		req := httptest.NewRequest(http.MethodPost, "/repo/commit-receipt", strings.NewReader(string(payload)))
		req.Header.Set("Authorization", "Bearer test-token")
		w := httptest.NewRecorder()
		d.commitReceiptHandler(w, req)
		want := http.StatusNoContent
		if path != root {
			want = http.StatusConflict
		}
		if w.Code != want {
			t.Fatalf("daemon receipt: HTTP %d: %s", w.Code, w.Body)
		}
		select {
		case got := <-receipts:
			if !expected || got["repo_url"] != repo || got["sha"] != sha || got["task_id"] != "test-task" {
				t.Fatalf("unexpected receipt: %v", got)
			}
			if len(sources) > 0 {
				raw, _ := got["sources"].([]any)
				if len(raw) != len(sources) {
					t.Fatalf("wrong sources: %v", raw)
				}
				for _, source := range raw {
					if !slices.Contains(sources, source.(string)) {
						t.Fatalf("unexpected source %v", source)
					}
				}
			}
		default:
			if expected {
				t.Fatal("daemon did not forward receipt")
			}
		}
	}

	cli := filepath.Join(root, "fake-multica")
	if err := os.WriteFile(cli, []byte(`#!/bin/sh
[ "$1 $2" = 'repo report-commit' ] || exit 1
if [ "$#" -gt 3 ]; then printf '%s\n' "$*" > .git/rewrite-hook-calls; else printf '%s\n' "$3" >> .git/receipt-hook-calls; fi
# Keep the squash marker for the daemon delivery simulated by the test.
test ! -f .git/multica-squash-sources
`), 0755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("MULTICA_CLI_PATH", cli)
	t.Setenv("MULTICA_TASK_ID", "test-task")
	check := func(t *testing.T, want string) {
		t.Helper()
		got, _, _, err := neutralCommitChange(t.Context(), root, initial)
		if err != nil || got != want {
			t.Fatalf("commit SHA = %q, %v, want %q", got, err, want)
		}
	}
	check(t, "")
	git("commit", "--allow-empty", "-m", "Normal")
	normal := git("rev-parse", "HEAD")
	check(t, normal)
	report(t, root, normal, true)
	report(t, t.TempDir(), normal, false)
	git("commit", "--amend", "--allow-empty", "-m", "Amended")
	amended := git("rev-parse", "HEAD")
	check(t, amended)
	report(t, root, amended, true, normal)
	report(t, root, normal, false)
	git("switch", "-c", "topic")
	check(t, "")
	git("commit", "--allow-empty", "-m", "Side")
	side := git("rev-parse", "HEAD")
	git("switch", "main")
	git("merge", "--ff-only", "topic")
	check(t, "")
	report(t, root, side, false)
	git("switch", "-c", "other")
	git("commit", "--allow-empty", "-m", "Other")
	other := git("rev-parse", "HEAD")
	git("switch", "main")
	git("merge", "--no-ff", "--no-edit", "other")
	merged := git("rev-parse", "HEAD")
	check(t, merged)
	report(t, root, merged, true)
	calls, err := os.ReadFile(filepath.Join(root, ".git", "receipt-hook-calls"))
	if err != nil {
		t.Fatal(err)
	}
	want := strings.Join([]string{normal, amended, side, side, other, merged}, "\n")
	if strings.TrimSpace(string(calls)) != want {
		t.Fatalf("hook calls %q; want %q", calls, want)
	}
	for _, sha := range []string{normal, amended, merged} {
		if message := git("show", "-s", "--format=%B", sha); strings.Contains(message, "Co-authored-by:") || strings.Contains(message, "Multica-Run:") {
			t.Fatalf("private trailer for %s: %s", sha, message)
		}
	}
	t.Run("reused checkout", func(t *testing.T) {
		git("remote", "add", "origin", repo)
		if err := os.WriteFile(filepath.Join(root, ".git", "multica-commit-trailer"), []byte("__NONE__\n"), 0600); err != nil {
			t.Fatal(err)
		}
		d.clearActiveRepoCheckoutTask("test-token")
		d.registerActiveRepoCheckoutTask("test-token", activeRepoCheckoutTask{WorkspaceID: "test-workspace", TaskID: "test-task", WorkDir: root, AgentGitIdentityMode: "bot"})
		git("commit", "--allow-empty", "-m", "Later run")
		report(t, root, git("rev-parse", "HEAD"), true)
	})
	t.Run("cherry pick and revert", func(t *testing.T) {
		git("switch", "-c", "replay")
		if err := os.WriteFile(filepath.Join(root, "fixture"), []byte("fixture"), 0600); err != nil {
			t.Fatal(err)
		}
		git("add", "fixture")
		git("commit", "-m", "Replay source")
		original := git("rev-parse", "HEAD")
		git("switch", "main")
		git("cherry-pick", original)
		picked := git("rev-parse", "HEAD")
		t.Run("cherry-pick", func(t *testing.T) { check(t, picked); report(t, root, picked, true, strings.Repeat("0", 40)) })
		git("revert", "--no-edit", picked)
		t.Run("revert", func(t *testing.T) { sha := git("rev-parse", "HEAD"); check(t, sha); report(t, root, sha, true) })
	})
	t.Run("rebase hook", func(t *testing.T) {
		git("switch", "replay")
		original := git("rev-parse", "HEAD")
		git("rebase", "--reapply-cherry-picks", "--empty=keep", "--onto", "main", "replay^", "replay")
		input, err := os.ReadFile(filepath.Join(root, ".git", "rewrite-hook-calls"))
		if err != nil {
			t.Fatal(err)
		}
		newSHA := git("rev-parse", "HEAD")
		if fields := strings.Fields(string(input)); len(fields) != 4 || fields[3] != original || fields[2] != newSHA {
			t.Fatalf("unexpected rewrite mapping %q", input)
		}
		report(t, root, newSHA, true, original)
	})

	t.Run("squash source captured from Git", func(t *testing.T) {
		git("switch", "main")
		git("switch", "-c", "squash-source")
		if err := os.WriteFile(filepath.Join(root, "squash-file"), []byte("squash"), 0600); err != nil {
			t.Fatal(err)
		}
		git("add", "squash-file")
		git("commit", "-m", "Squash source")
		source := git("rev-parse", "HEAD")
		git("switch", "main")
		git("merge", "--squash", "squash-source")
		git("commit", "-m", "Squashed")
		report(t, root, git("rev-parse", "HEAD"), true, source)
	})

}
