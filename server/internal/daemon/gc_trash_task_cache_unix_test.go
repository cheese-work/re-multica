//go:build unix

package daemon

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"testing"

	"github.com/multica-ai/multica/server/internal/daemon/execenv"
)

// A daemon killed mid-task never runs the post-run cache purge, so GC is what
// has to remove the Go module cache left behind: 0444 files in 0555 dirs.

// seedCrashLeftover builds a task root holding such a leftover, plus a link
// from inside the cache to a read-only dir outside the root.
func seedCrashLeftover(t *testing.T, taskRoot string, cachePath ...string) (outside string) {
	t.Helper()
	if os.Geteuid() == 0 {
		t.Skip("root ignores directory write permission")
	}
	outside = t.TempDir()
	mod := filepath.Join(taskRoot, execenv.TaskCacheDirName, "go-mod", "m@v1")
	if len(cachePath) != 0 {
		mod = filepath.Join(taskRoot, cachePath[0], "m@v1")
	}
	for _, dir := range []string{mod, filepath.Join(outside, "keep")} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "m.go"), []byte("abcdef"), 0o444); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Symlink(filepath.Join(outside, "keep"), filepath.Join(filepath.Dir(mod), "link")); err != nil {
		t.Fatal(err)
	}
	for _, dir := range []string{mod, filepath.Dir(mod), filepath.Join(outside, "keep")} {
		if err := os.Chmod(dir, 0o555); err != nil {
			t.Fatal(err)
		}
	}
	// Let t.TempDir clean up even when the test fails.
	base := filepath.Dir(taskRoot)
	t.Cleanup(func() {
		for _, root := range []string{base, outside} {
			_ = filepath.WalkDir(root, func(p string, d fs.DirEntry, _ error) error {
				if d != nil && d.IsDir() {
					_ = os.Chmod(p, 0o755)
				}
				return nil
			})
		}
	})
	return outside
}

func assertRemovedAndOutsideUntouched(t *testing.T, removed, outside string) {
	t.Helper()
	if _, err := os.Lstat(removed); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("%s still exists (err = %v)", removed, err)
	}
	info, err := os.Stat(filepath.Join(outside, "keep"))
	if err != nil {
		t.Fatalf("link target outside the task root: %v", err)
	}
	if got := info.Mode().Perm(); got != 0o555 {
		t.Errorf("link target mode = %o, want 555", got)
	}
	if _, err := os.Stat(filepath.Join(outside, "keep", "m.go")); err != nil {
		t.Errorf("file behind the link: %v", err)
	}
}

func TestTrashDrainRemovesCrashLeftoverTaskCache(t *testing.T) {
	workspaces := t.TempDir()
	entry := filepath.Join(workspaces, gcTrashDirName, gcTrashEntryPrefix+"crashed")
	outside := seedCrashLeftover(t, entry)

	removed, failed := newTrashManager(workspaces, slog.Default()).DrainOnce(context.Background())
	if removed != 1 || failed != 0 {
		t.Errorf("DrainOnce = (%d removed, %d failed), want (1, 0)", removed, failed)
	}
	assertRemovedAndOutsideUntouched(t, entry, outside)
}

// Without a trash dir GC deletes the task root itself.
func TestGCSyncRemoveDeletesCrashLeftoverTaskCache(t *testing.T) {
	taskRoot := filepath.Join(t.TempDir(), "task")
	outside := seedCrashLeftover(t, taskRoot)

	if err := (&Daemon{}).removeDirAsyncOrSync(taskRoot); err != nil {
		t.Errorf("removeDirAsyncOrSync: %v", err)
	}
	assertRemovedAndOutsideUntouched(t, taskRoot, outside)
}

func TestTrashRemovesReadOnlyModuleCaches(t *testing.T) {
	for _, cache := range []string{"go-mod", filepath.Join(".cache", "gomod")} {
		for _, async := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/async=%t", cache, async), func(t *testing.T) {
				workspaces := t.TempDir()
				entry := filepath.Join(workspaces, gcTrashDirName, gcTrashEntryPrefix+"modules")
				outside := seedCrashLeftover(t, entry, cache)
				if err := os.Chmod(entry, 0o555); err != nil {
					t.Fatal(err)
				}
				if async {
					removed, failed := newTrashManager(workspaces, slog.Default()).DrainOnce(context.Background())
					if removed != 1 || failed != 0 {
						t.Errorf("DrainOnce = (%d, %d), want (1, 0)", removed, failed)
					}
				} else if err := (&Daemon{}).removeDirAsyncOrSync(entry); err != nil {
					t.Errorf("removeDirAsyncOrSync: %v", err)
				}
				assertRemovedAndOutsideUntouched(t, entry, outside)
			})
		}
	}
}
