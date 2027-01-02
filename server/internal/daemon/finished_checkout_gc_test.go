package daemon

import (
	"bytes"
	"context"
	"fmt"
	"io/fs"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"testing"
	"time"
)

func TestFinishedCheckoutEstimate(t *testing.T) {
	seed := createGCGitRepo(t)
	root := t.TempDir()
	checkout := filepath.Join(root, "workdir", "repo")
	runGitForGC(t, "", "clone", "--no-hardlinks", seed, checkout)
	useLiveGCOrigin(t, checkout)
	origins := map[string]struct{}{runGitForGC(t, checkout, "remote", "get-url", "origin"): {}}
	if err := os.WriteFile(filepath.Join(root, "report.txt"), []byte("report\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	report, err := estimateFinishedCheckouts(t.Context(), root, origins)
	if err != nil || report.reclaimable <= 0 || report.allocated <= report.reclaimable {
		t.Fatalf("estimate=%+v err=%v", report, err)
	}
	t.Logf("fixture allocated bytes: before=%d reclaimable=%d retained=%d", report.allocated, report.reclaimable, report.allocated-report.reclaimable)
	if got := dirSize(root); got != report.logical {
		t.Fatalf("dry run changed the fixture size: got %d, want %d", got, report.logical)
	}
	if report, err := estimateFinishedCheckouts(t.Context(), root, map[string]struct{}{}); err != nil || report.reclaimable != 0 {
		t.Fatalf("unassigned origin: candidate=%d err=%v", report.reclaimable, err)
	}
	for _, name := range []string{"dirty", "ignored", "linked_path"} {
		t.Run(name, func(t *testing.T) {
			path := filepath.Join(checkout, name)
			if name == "linked_path" {
				if err := os.Symlink(root, path); err != nil {
					t.Fatal(err)
				}
			} else {
				if name == "ignored" {
					if err := os.WriteFile(filepath.Join(checkout, ".git", "info", "exclude"), []byte("/ignored\n"), 0o600); err != nil {
						t.Fatal(err)
					}
					if err := os.Mkdir(path, 0o700); err != nil {
						t.Fatal(err)
					}
					defer os.Remove(path)
					path = filepath.Join(path, "fixture")
				}
				if err := os.WriteFile(path, []byte("keep\n"), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			defer os.Remove(path)
			report, err := estimateFinishedCheckouts(t.Context(), root, origins)
			if err != nil || report.reclaimable != 0 || report.kept[name] == 0 {
				t.Fatalf("estimate=%+v err=%v", report, err)
			}
			if name == "ignored" && report.ignoredFolders["ignored"] != 5 {
				t.Fatalf("ignored folders: %v", report.ignoredFolders)
			}
		})
	}
}

func TestFinishedCheckoutEstimateExcludesExternalHardlinks(t *testing.T) {
	seed := createGCGitRepo(t)
	root := t.TempDir()
	checkout := filepath.Join(root, "workdir", "repo")
	runGitForGC(t, "", "clone", seed, checkout)
	useLiveGCOrigin(t, checkout)
	origins := map[string]struct{}{runGitForGC(t, checkout, "remote", "get-url", "origin"): {}}
	report, err := estimateFinishedCheckouts(t.Context(), root, origins)
	if err != nil || report.reclaimable == 0 || report.kept["shared_hardlinks"] == 0 ||
		report.reclaimable+report.kept["shared_hardlinks"] != report.allocated {
		t.Fatalf("estimate=%+v err=%v", report, err)
	}
	t.Logf("fixture with hardlinks: allocated=%d reclaimable=%d shared=%d", report.allocated, report.reclaimable, report.kept["shared_hardlinks"])
}

func TestFinishedCheckoutEstimateKeepsSubmodule(t *testing.T) {
	root := t.TempDir()
	checkout := filepath.Join(root, "workdir", "repo")
	pushedGCRepo(t, checkout)
	addPushedSubmodule(t, checkout)
	report, err := estimateFinishedCheckouts(t.Context(), root, map[string]struct{}{})
	if err != nil || report.reclaimable != 0 || report.kept["submodule"] == 0 {
		t.Fatalf("estimate=%+v err=%v", report, err)
	}
}

func TestFinishedCheckoutEstimateSkipsActiveRoot(t *testing.T) {
	t.Setenv("MULTICA_GC_FINISHED_CHECKOUTS", "log")
	root := t.TempDir()
	if err := os.Mkdir(filepath.Join(root, "workdir"), 0o700); err != nil {
		t.Fatal(err)
	}
	var logs bytes.Buffer
	log := slog.New(slog.NewTextHandler(&logs, nil))
	d := new(Daemon)
	first := d.markActiveEnvRoot(root)
	second := d.markActiveEnvRoot(root)
	first()
	d.logFinishedCheckoutEstimate(t.Context(), root, nil, log)
	if logs.Len() != 0 {
		t.Fatalf("estimated an active root: %s", &logs)
	}
	second()
	d.logFinishedCheckoutEstimate(t.Context(), root, nil, log)
	if logs.Len() == 0 {
		t.Fatal("missing estimate for inactive root")
	}
}

func TestFinishedCheckoutEstimateCountsOnlyIgnoredFiles(t *testing.T) {
	for _, symlink := range []bool{false, true} {
		name := "regular"
		if symlink {
			name = "symlink"
		}
		t.Run(name, func(t *testing.T) {
			checkout := filepath.Join(t.TempDir(), "workdir", "repo")
			pushedGCRepo(t, checkout)
			app := filepath.Join(checkout, "apps")
			if err := os.MkdirAll(app, 0o700); err != nil {
				t.Fatal(err)
			}
			for path, content := range map[string][]byte{
				"apps/source": bytes.Repeat([]byte("x"), 100000),
				"apps/cache":  []byte("12345"),
				".gitignore":  []byte("/apps/cache\n/apps/link\n"),
			} {
				if err := os.WriteFile(filepath.Join(checkout, path), content, 0o600); err != nil {
					t.Fatal(err)
				}
			}
			runGitForGC(t, checkout, "add", ".gitignore", "apps/source")
			runGitForGC(t, checkout, "-c", "commit.gpgsign=false", "commit", "-m", "track source")
			if symlink {
				if err := os.Symlink(t.TempDir(), filepath.Join(app, "link")); err != nil {
					t.Fatal(err)
				}
			}
			report, err := estimateFinishedCheckouts(t.Context(), filepath.Dir(filepath.Dir(checkout)), nil)
			if err != nil || report.ignoredFolders["apps"] != 5 || report.reclaimable != 0 {
				t.Fatalf("estimate=%+v err=%v", report, err)
			}
		})
	}
}

func TestFinishedCheckoutEstimateCountsIgnoredNestedRepository(t *testing.T) {
	root := t.TempDir()
	checkout := filepath.Join(root, "workdir", "repo")
	pushedGCRepo(t, checkout)
	nested := filepath.Join(checkout, "apps", "mirror")
	pushedGCRepo(t, nested)
	if err := os.WriteFile(filepath.Join(checkout, ".git", "info", "exclude"), []byte("/apps/mirror/\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(checkout, "apps", "source"), []byte("source"), 0o600); err != nil {
		t.Fatal(err)
	}
	runGitForGC(t, checkout, "add", "apps/source")
	runGitForGC(t, checkout, "-c", "commit.gpgsign=false", "commit", "-m", "track source")

	report, err := estimateFinishedCheckouts(t.Context(), root, nil)
	want := dirSize(nested)
	if err != nil || want <= 0 || report.ignoredFolders["apps"] != want || report.reclaimable != 0 {
		t.Fatalf("estimate=%+v err=%v, want %d ignored bytes in apps", report, err, want)
	}
}

func TestFinishedCheckoutEstimateSkipsVanishedFile(t *testing.T) {
	root := t.TempDir()
	objects := filepath.Join(root, "workdir", "repo", ".git", "objects")
	if err := os.MkdirAll(objects, 0o700); err != nil {
		t.Fatal(err)
	}
	lock := filepath.Join(objects, "maintenance.lock")
	kept := []byte("remaining bytes")
	if err := os.WriteFile(lock, []byte("temporary lock"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(objects, "survivor"), kept, 0o600); err != nil {
		t.Fatal(err)
	}

	removed := false
	walk := func(root string, visit fs.WalkDirFunc) error {
		return filepath.WalkDir(root, func(path string, entry fs.DirEntry, err error) error {
			// Remove the lock after WalkDir has listed it and before Info stats it.
			if path == lock && err == nil {
				if err := os.Remove(path); err != nil {
					t.Fatal(err)
				}
				removed = true
			}
			return visit(path, entry, err)
		})
	}
	report, err := estimateFinishedCheckoutsWithWalk(t.Context(), root, nil, walk)
	if !removed {
		t.Fatal("walk did not encounter the lock file")
	}
	if err != nil || report.logical != int64(len(kept)) || report.reclaimable != 0 {
		t.Fatalf("estimate=%+v err=%v, want %d logical bytes and no reclaimable bytes", report, err, len(kept))
	}
}

func TestFinishedCheckoutEstimateSurvivesIgnoredScanTimeout(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("requires a shell wrapper for Git")
	}
	root := t.TempDir()
	checkout := filepath.Join(root, "workdir", "repo")
	pushedGCRepo(t, checkout)
	if err := os.WriteFile(filepath.Join(checkout, ".git", "info", "exclude"), []byte("/cache\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(checkout, "cache"), []byte("cache"), 0o600); err != nil {
		t.Fatal(err)
	}
	git, err := exec.LookPath("git")
	if err != nil {
		t.Fatal(err)
	}
	bin := t.TempDir()
	wrapper := fmt.Sprintf("#!/bin/sh\nif [ \"$3\" = ls-files ] && [ \"$4\" = --others ]; then command -p sleep 30; exit; fi\nexec %q \"$@\"\n", git)
	if err := os.WriteFile(filepath.Join(bin, "git"), []byte(wrapper), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))

	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
	defer cancel()
	report, err := estimateFinishedCheckouts(ctx, root, nil)
	if ctx.Err() != context.DeadlineExceeded || err != nil || report.ignoredScanFailures != 1 || report.allocated == 0 ||
		report.kept["ignored"] != report.allocated || report.reclaimable != 0 {
		t.Fatalf("estimate=%+v err=%v", report, err)
	}
}
