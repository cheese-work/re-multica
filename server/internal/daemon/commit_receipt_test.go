package daemon

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"

	"os"
	"os/exec"
	"path/filepath"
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
	receipts := make(chan map[string]string, 8)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/daemon/workspaces/test-workspace/github/commit-receipts" || r.Header.Get("Authorization") != "Bearer daemon-token" {
			http.Error(w, "unexpected receipt request", http.StatusForbidden)
			return
		}
		var receipt map[string]string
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
	d.registerActiveRepoCheckoutTask("test-token", activeRepoCheckoutTask{WorkspaceID: "test-workspace", TaskID: "test-task"})
	const repo = "https://github.com/tevo-studio/fixture"
	if err := d.registerCommitReceiptCheckout(t.Context(), "test-token", root, repo); err != nil {
		t.Fatal(err)
	}
	report := func(path, sha string, expected bool) {
		t.Helper()
		payload, err := json.Marshal(map[string]string{"path": path, "sha": sha})
		if err != nil {
			t.Fatal(err)
		}
		req := httptest.NewRequest(http.MethodPost, "/repo/commit-receipt", strings.NewReader(string(payload)))
		req.Header.Set("Authorization", "Bearer test-token")
		w := httptest.NewRecorder()
		d.commitReceiptHandler(w, req)
		if w.Code != http.StatusNoContent {
			t.Fatalf("daemon receipt: HTTP %d: %s", w.Code, w.Body)
		}
		select {
		case got := <-receipts:
			if !expected || got["repo_url"] != repo || got["sha"] != sha || got["task_id"] != "test-task" {
				t.Fatalf("unexpected receipt: %v", got)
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
printf '%s\n' "$3" >> .git/receipt-hook-calls
`), 0755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("MULTICA_CLI_PATH", cli)
	t.Setenv("MULTICA_TASK_ID", "test-task")
	check := func(want string) {
		t.Helper()
		got, err := newNeutralCommitSHA(t.Context(), root, initial)
		if err != nil || got != want {
			t.Fatalf("commit SHA = %q, %v, want %q", got, err, want)
		}
	}
	check("")
	git("commit", "--allow-empty", "-m", "Normal")
	normal := git("rev-parse", "HEAD")
	check(normal)
	report(root, normal, true)
	report(t.TempDir(), normal, false)
	git("commit", "--amend", "--allow-empty", "-m", "Amended")
	amended := git("rev-parse", "HEAD")
	check(amended)
	report(root, amended, true)
	report(root, normal, false)
	git("switch", "-c", "topic")
	check("")
	git("commit", "--allow-empty", "-m", "Side")
	side := git("rev-parse", "HEAD")
	git("switch", "main")
	git("merge", "--ff-only", "topic")
	check("")
	report(root, side, false)
	git("switch", "-c", "other")
	git("commit", "--allow-empty", "-m", "Other")
	other := git("rev-parse", "HEAD")
	git("switch", "main")
	git("merge", "--no-ff", "--no-edit", "other")
	merged := git("rev-parse", "HEAD")
	check(merged)
	report(root, merged, true)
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
}
