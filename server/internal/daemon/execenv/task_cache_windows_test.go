//go:build windows

package execenv

import (
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

// From Go 1.23, Lstat reports a junction as ModeIrregular with neither ModeDir
// nor ModeSymlink, so PurgeTaskCacheDir unlinks a junction root through its
// "not a directory" branch. These tests pin that. mklink /J is used directly so
// the shape is exercised even on a runner where symlinks are permitted.
func createTaskCacheJunction(t *testing.T, link, target string) {
	t.Helper()
	if out, err := exec.Command("cmd", "/d", "/c", "mklink", "/J", link, target).CombinedOutput(); err != nil {
		t.Fatalf("mklink /J: %s: %v", out, err)
	}
}

// readOnlyHostDir returns a dir outside any task, holding a subdir and a file,
// with the read-only attribute set on both dirs.
func readOnlyHostDir(t *testing.T) (dirs []string, file string) {
	t.Helper()
	host := filepath.Join(t.TempDir(), "host")
	sub := filepath.Join(host, "sub")
	if err := os.MkdirAll(sub, 0o755); err != nil {
		t.Fatal(err)
	}
	file = filepath.Join(sub, "keep.txt")
	if err := os.WriteFile(file, []byte("host"), 0o644); err != nil {
		t.Fatal(err)
	}
	dirs = []string{host, sub}
	for _, dir := range dirs {
		if err := os.Chmod(dir, 0o555); err != nil {
			t.Fatal(err)
		}
	}
	t.Cleanup(func() {
		for _, dir := range dirs {
			_ = os.Chmod(dir, 0o755)
		}
	})
	return dirs, file
}

func assertHostDirUntouched(t *testing.T, dirs []string, file string) {
	t.Helper()
	for _, dir := range dirs {
		info, err := os.Lstat(dir)
		if err != nil {
			t.Fatalf("junction target %s: %v", dir, err)
		}
		if info.Mode().Perm()&0o200 != 0 {
			t.Errorf("junction target %s lost its read-only attribute", dir)
		}
	}
	if _, err := os.Stat(file); err != nil {
		t.Errorf("file behind the junction: %v", err)
	}
}

// The env root reset purges the task cache whether or not isolation is on, so
// a junction planted there must be unlinked, never entered.
func TestTaskCacheJunction_ResetKeepsTargetAttributes(t *testing.T) {
	params := RootDirParams{
		WorkspacesRoot: t.TempDir(),
		WorkspaceID:    "11111111-1111-1111-1111-111111111111",
		TaskID:         "22222222-2222-2222-2222-222222222222",
	}
	claim, err := ClaimEnvRoot(params)
	if err != nil {
		t.Fatalf("claim: %v", err)
	}
	cacheDir := filepath.Join(claim.rootDir, TaskCacheDirName)
	claim.Release()
	dirs, file := readOnlyHostDir(t)
	createTaskCacheJunction(t, cacheDir, dirs[0])
	info, err := os.Lstat(cacheDir)
	if err != nil {
		t.Fatalf("lstat junction: %v", err)
	}
	t.Logf("junction Lstat mode = %v, IsDir = %t", info.Mode(), info.IsDir())
	if info.IsDir() {
		t.Error("Lstat reports the junction as a directory, so the purge would enter it")
	}

	next, err := ClaimEnvRoot(params)
	if err != nil {
		t.Fatalf("claim again: %v", err)
	}
	defer next.Release()
	if _, err := os.Lstat(cacheDir); !os.IsNotExist(err) {
		t.Errorf("junction survived the reset (err = %v)", err)
	}
	assertHostDirUntouched(t, dirs, file)
}

// Control for the two tests around it: entering the junction does clear the
// attribute they check, so they would fail if the purge entered it.
func TestTaskCacheJunction_EnteringItWouldClearAttributes(t *testing.T) {
	link := filepath.Join(t.TempDir(), TaskCacheDirName)
	dirs, _ := readOnlyHostDir(t)
	createTaskCacheJunction(t, link, dirs[0])

	root, err := os.OpenRoot(link)
	if err != nil {
		t.Fatalf("open through junction: %v", err)
	}
	defer root.Close()
	if err := root.Chmod("sub", 0o700); err != nil {
		t.Fatalf("chmod through junction: %v", err)
	}
	info, err := os.Lstat(dirs[1])
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm()&0o200 == 0 {
		t.Error("chmod through the junction left the target read-only")
	}
}

func TestTaskCacheJunction_PurgeKeepsNestedTargetAttributes(t *testing.T) {
	cacheDir := filepath.Join(t.TempDir(), TaskCacheDirName)
	if err := os.MkdirAll(cacheDir, 0o755); err != nil {
		t.Fatal(err)
	}
	dirs, file := readOnlyHostDir(t)
	createTaskCacheJunction(t, filepath.Join(cacheDir, "link"), dirs[0])

	if _, err := PurgeTaskCacheDir(cacheDir); err != nil {
		t.Fatalf("purge: %v", err)
	}
	if _, err := os.Lstat(cacheDir); !os.IsNotExist(err) {
		t.Errorf("task cache survived the purge (err = %v)", err)
	}
	assertHostDirUntouched(t, dirs, file)
}
