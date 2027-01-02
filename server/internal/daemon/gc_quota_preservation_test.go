package daemon

import (
	"context"
	"net/http"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/multica-ai/multica/server/internal/daemon/execenv"
)

func TestGCPreservesUnpublishedWork(t *testing.T) {
	for _, tc := range []struct {
		name      string
		terminal  bool
		committed bool
		expired   bool
	}{
		{"terminal dirty", true, false, false},
		{"terminal unpushed", true, true, false},
		{"expired terminal unpushed", true, true, true},
		{"expired open unpushed", false, true, true},
		{"open dirty control", false, false, false},
		{"open unpushed control", false, true, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			status, category := "in_progress", "started"
			if tc.terminal {
				status, category = "done", "done"
			}
			finishedAt := time.Now().Add(-time.Hour)
			if tc.expired {
				finishedAt = time.Now().Add(-30 * 24 * time.Hour)
			}
			d := newGCTestDaemon(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write([]byte(`{"issues":[{"id":"issue1","found":true,"status":"` + status + `","category":"` + category + `","updated_at":"` + finishedAt.UTC().Format(time.RFC3339) + `"}]}`))
			}))
			d.cfg.GCTTL = 24 * time.Hour
			d.cfg.GCCompletedTaskTTL = 14 * 24 * time.Hour
			d.cfg.GCArtifactTTL = 0
			d.cfg.GCUnchangedCheckoutTTL = 24 * time.Hour
			taskDir := createTaskDir(t, d.cfg.WorkspacesRoot, "ws1", "task1", &execenv.GCMeta{
				Kind: execenv.GCKindIssue, IssueID: "issue1", TaskID: "task1", WorkspaceID: "ws1", CompletedAt: finishedAt,
			})
			repo := filepath.Join(taskDir, "workdir", "repo")
			if err := os.MkdirAll(filepath.Dir(repo), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.Rename(createGCGitRepo(t), repo); err != nil {
				t.Fatal(err)
			}
			remote := filepath.Join(t.TempDir(), "remote.git")
			runGitForGC(t, "", "init", "--bare", remote)
			runGitForGC(t, repo, "remote", "add", "origin", remote)
			runGitForGC(t, repo, "push", "-u", "origin", "main")
			file := filepath.Join(repo, "README.md")
			const work = "unpublished task work\n"
			if err := os.WriteFile(file, []byte(work), 0o644); err != nil {
				t.Fatal(err)
			}
			if tc.committed {
				runGitForGC(t, repo, "add", "README.md")
				runGitForGC(t, repo, "-c", "commit.gpgsign=false", "commit", "-m", "unpublished work")
			}
			t.Logf("Git state before quota: %s", inspectCheckoutGitState(context.Background(), repo))
			preview := d.RunManualGC(context.Background(), ManualGCOptions{DryRun: true, HasMaxBytes: true, MaxBytes: 1})
			for _, item := range preview.Items {
				if item.Action == "remove_task_dir" && item.Path == taskDir {
					t.Error("dry-run proposes removing unpublished work")
				}
			}
			d.RunManualGC(context.Background(), ManualGCOptions{HasMaxBytes: true, MaxBytes: 1})
			if got, err := os.ReadFile(file); err != nil || string(got) != work {
				t.Fatalf("cleanup lost unpublished work: %q (%v)", got, err)
			}
		})
	}
}

func TestGCQuotaPreservesGitWorkAtDifferentDepths(t *testing.T) {
	for _, relative := range []string{".", "wrapper/repo"} {
		for _, state := range []string{"dirty", "unpushed", "stash", "unknown", "clean"} {
			t.Run(relative+"/"+state, func(t *testing.T) {
				d := newGCTestDaemon(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
					w.Header().Set("Content-Type", "application/json")
					_, _ = w.Write([]byte(`{"issues":[{"id":"issue1","found":true,"status":"done","category":"done","updated_at":"` + time.Now().Add(-time.Hour).UTC().Format(time.RFC3339) + `"}]}`))
				}))
				d.cfg.GCTTL = 24 * time.Hour
				d.cfg.GCCompletedTaskTTL = 14 * 24 * time.Hour
				d.cfg.GCArtifactTTL = 0
				taskDir := createTaskDir(t, d.cfg.WorkspacesRoot, "ws1", "task1", &execenv.GCMeta{
					Kind: execenv.GCKindIssue, IssueID: "issue1", TaskID: "task1", WorkspaceID: "ws1", CompletedAt: time.Now().Add(-time.Hour),
				})
				repo := filepath.Join(taskDir, "workdir", relative)
				if err := os.MkdirAll(filepath.Dir(repo), 0o755); err != nil {
					t.Fatal(err)
				}
				if err := os.Rename(createGCGitRepo(t), repo); err != nil {
					t.Fatal(err)
				}
				remote := filepath.Join(t.TempDir(), "remote.git")
				runGitForGC(t, "", "init", "--bare", remote)
				runGitForGC(t, repo, "remote", "add", "origin", remote)
				runGitForGC(t, repo, "push", "-u", "origin", "main")
				file := filepath.Join(repo, "README.md")
				const work = "unpublished checkout work\n"
				if state != "clean" && state != "unknown" {
					if err := os.WriteFile(file, []byte(work), 0o644); err != nil {
						t.Fatal(err)
					}
				}
				switch state {
				case "unpushed":
					runGitForGC(t, repo, "add", "README.md")
					runGitForGC(t, repo, "-c", "commit.gpgsign=false", "commit", "-m", "unpublished work")
				case "stash":
					runGitForGC(t, repo, "stash", "push", "-m", "unfinished work")
				case "unknown":
					runGitForGC(t, repo, "remote", "remove", "origin")
				}
				if state == "clean" {
					useLiveGCOrigin(t, repo)
				}
				preview := d.RunManualGC(context.Background(), ManualGCOptions{DryRun: true, HasMaxBytes: true, MaxBytes: 1})
				planned := false
				for _, item := range preview.Items {
					if item.Action == "remove_task_dir" && item.Path == taskDir {
						planned = true
					}
				}
				if planned != (state == "clean") {
					t.Fatalf("dry-run whole-task removal = %v for %s", planned, state)
				}
				d.RunManualGC(context.Background(), ManualGCOptions{HasMaxBytes: true, MaxBytes: 1})
				if state == "clean" {
					if _, err := os.Stat(taskDir); !os.IsNotExist(err) {
						t.Fatalf("clean pushed control was not reclaimed: %v", err)
					}
					return
				}
				if _, err := os.Stat(filepath.Join(repo, ".git")); err != nil {
					t.Fatalf("quota removed protected %s checkout: %v", state, err)
				}
				if state == "stash" {
					runGitForGC(t, repo, "stash", "pop")
				}
				if state != "unknown" {
					if got, err := os.ReadFile(file); err != nil || string(got) != work {
						t.Fatalf("unpublished work was not recoverable: %q (%v)", got, err)
					}
				}
			})
		}
	}
}

func TestGCQuotaAndRetentionCountHardlinksOnce(t *testing.T) {
	d := newGCTestDaemon(t, http.NewServeMux())
	task := createTaskDir(t, d.cfg.WorkspacesRoot, "ws1", "task1", &execenv.GCMeta{
		Kind: execenv.GCKindIssue, IssueID: "issue1", TaskID: "task1", WorkspaceID: "ws1", CompletedAt: time.Now(),
	})
	checkout := filepath.Join(task, "workdir", "repo")
	seed := createGCGitRepo(t)
	runGitForGC(t, "", "clone", seed, checkout)
	useLiveGCOrigin(t, checkout)
	source := filepath.Join(checkout, ".git", "fixture")
	const size = 64 << 10
	if err := os.WriteFile(source, make([]byte, size), 0o600); err != nil {
		t.Fatal(err)
	}
	other := filepath.Join(d.cfg.WorkspacesRoot, ".fixture-hardlink")
	if err := os.Link(source, other); err != nil {
		t.Skipf("hardlinks unavailable: %v", err)
	}

	stats := &gcStats{retained: map[string]string{checkout: "undetermined", filepath.Dir(source): "tracked", other: "active"}}
	kept := stats.retainedBytes(t.Context(), make(map[inodeKey]struct{}))
	if got, want := kept["undetermined"]+kept["tracked"]+kept["active"], dirSize(checkout); got != want {
		t.Fatalf("retained bytes = %d, want %d", got, want)
	}
	limit := dirSize(d.cfg.WorkspacesRoot) - size
	d.enforceDiskQuota(t.Context(), d.cfg.WorkspacesRoot, newGCRunContext(false, limit, nil), stats)
	if _, err := os.Stat(checkout); err != nil {
		t.Fatalf("quota evicted checkout under unique-byte limit: %v", err)
	}
}
