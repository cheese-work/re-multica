//go:build !windows

package execenv

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func writeCacheSeed(t *testing.T, path string, size int, mode os.FileMode) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatalf("mkdir %s: %v", filepath.Dir(path), err)
	}
	if err := os.WriteFile(path, make([]byte, size), mode); err != nil {
		t.Fatalf("write %s: %v", path, err)
	}
}

func cacheTestMode(t *testing.T, path string) os.FileMode {
	t.Helper()
	info, err := os.Lstat(path)
	if err != nil {
		t.Fatalf("lstat %s: %v", path, err)
	}
	return info.Mode()
}

// RC-233 (c): seeded caches inside the task cache dir are purged — including a
// read-only Go module cache — while a sibling host dir and the targets of
// symlinks pointing out of the cache dir survive with their modes unchanged.
func TestPurgeTaskCacheDirRemovesReadOnlyCachesAndLeavesHostFiles(t *testing.T) {
	base := t.TempDir()
	envRoot := filepath.Join(base, "envroot")
	cacheDir := filepath.Join(envRoot, TaskCacheDirName)

	// Host side: a sibling dir in the env root and a "host" dir outside it.
	sibling := filepath.Join(envRoot, "workdir", "keep.txt")
	writeCacheSeed(t, sibling, 10, 0o644)
	hostDir := filepath.Join(base, "host")
	hostFile := filepath.Join(hostDir, "secret.txt")
	writeCacheSeed(t, hostFile, 20, 0o444)
	if err := os.Chmod(hostDir, 0o555); err != nil {
		t.Fatalf("chmod host dir: %v", err)
	}
	t.Cleanup(func() { _ = os.Chmod(hostDir, 0o755) })

	// Cache side: 100 + 200 + 300 regular bytes, Go-modcache style read-only tree.
	writeCacheSeed(t, filepath.Join(cacheDir, "npm", "blob"), 100, 0o644)
	modFile := filepath.Join(cacheDir, "go-mod", "example.com", "m@v1.0.0", "m.go")
	writeCacheSeed(t, modFile, 200, 0o444)
	writeCacheSeed(t, filepath.Join(cacheDir, "go-build", "ab", "cd-d"), 300, 0o444)
	for _, dir := range []string{
		filepath.Dir(modFile),
		filepath.Dir(filepath.Dir(modFile)),
		filepath.Join(cacheDir, "go-build", "ab"),
	} {
		if err := os.Chmod(dir, 0o555); err != nil {
			t.Fatalf("chmod %s: %v", dir, err)
		}
	}
	// Links out of the cache dir, to a dir and to a file.
	if err := os.Symlink(hostDir, filepath.Join(cacheDir, "link-dir")); err != nil {
		t.Fatalf("symlink dir: %v", err)
	}
	if err := os.Symlink(hostFile, filepath.Join(cacheDir, "go-build", "link-file")); err != nil {
		t.Fatalf("symlink file: %v", err)
	}

	hostDirMode, hostFileMode, siblingMode := cacheTestMode(t, hostDir), cacheTestMode(t, hostFile), cacheTestMode(t, sibling)

	reclaimed, err := PurgeTaskCacheDir(cacheDir)
	if err != nil {
		t.Fatalf("PurgeTaskCacheDir: %v", err)
	}
	if reclaimed != 600 {
		t.Fatalf("bytes reclaimed = %d, want 600 (regular files only, links not followed)", reclaimed)
	}
	if _, err := os.Lstat(cacheDir); !os.IsNotExist(err) {
		t.Fatalf("cache dir still present after purge: %v", err)
	}
	if got := cacheTestMode(t, hostDir); got != hostDirMode {
		t.Fatalf("host dir mode = %v, want %v", got, hostDirMode)
	}
	if got := cacheTestMode(t, hostFile); got != hostFileMode {
		t.Fatalf("host file mode = %v, want %v", got, hostFileMode)
	}
	if got := cacheTestMode(t, sibling); got != siblingMode {
		t.Fatalf("sibling mode = %v, want %v", got, siblingMode)
	}
}

// A symlink planted in place of the cache dir is removed as a link; its target
// is never walked, chmodded or deleted.
func TestPurgeTaskCacheDirDoesNotFollowRootSymlink(t *testing.T) {
	base := t.TempDir()
	hostDir := filepath.Join(base, "host")
	hostFile := filepath.Join(hostDir, "keep.txt")
	writeCacheSeed(t, hostFile, 5, 0o444)
	if err := os.Chmod(hostDir, 0o555); err != nil {
		t.Fatalf("chmod host dir: %v", err)
	}
	t.Cleanup(func() { _ = os.Chmod(hostDir, 0o755) })
	cacheDir := filepath.Join(base, TaskCacheDirName)
	if err := os.Symlink(hostDir, cacheDir); err != nil {
		t.Fatalf("symlink: %v", err)
	}

	reclaimed, err := PurgeTaskCacheDir(cacheDir)
	if err != nil {
		t.Fatalf("PurgeTaskCacheDir: %v", err)
	}
	if reclaimed != 0 {
		t.Fatalf("bytes reclaimed = %d, want 0", reclaimed)
	}
	if _, err := os.Lstat(cacheDir); !os.IsNotExist(err) {
		t.Fatalf("planted link still present: %v", err)
	}
	if got := cacheTestMode(t, hostDir); got.Perm() != 0o555 {
		t.Fatalf("host dir mode = %v, want 0555", got)
	}
	if _, err := os.Stat(hostFile); err != nil {
		t.Fatalf("host file removed through link: %v", err)
	}
}

func TestPurgeTaskCacheDirMissingIsNoop(t *testing.T) {
	reclaimed, err := PurgeTaskCacheDir(filepath.Join(t.TempDir(), "absent"))
	if err != nil || reclaimed != 0 {
		t.Fatalf("PurgeTaskCacheDir(missing) = %d, %v; want 0, nil", reclaimed, err)
	}
}

func TestTaskCacheEnvPointsAtCacheDirUnlessCustomEnvSetsIt(t *testing.T) {
	dir := filepath.Join(t.TempDir(), TaskCacheDirName)
	got := TaskCacheEnv(dir, map[string]string{"NPM_CONFIG_CACHE": "/mine/npm", "GOCACHE": "/mine/go"})
	for _, key := range []string{"XDG_CACHE_HOME", "GOMODCACHE", "GRADLE_USER_HOME", "PIP_CACHE_DIR"} {
		v, ok := got[key]
		if !ok {
			t.Fatalf("%s not set; got %v", key, got)
		}
		if v != dir && !strings.HasPrefix(v, dir+string(filepath.Separator)) {
			t.Fatalf("%s = %q, want a path under %q", key, v, dir)
		}
	}
	// A custom_env entry for the same variable (any letter case) wins.
	for _, key := range []string{"npm_config_cache", "GOCACHE"} {
		if v, ok := got[key]; ok {
			t.Fatalf("%s = %q, want it left to custom_env", key, v)
		}
	}
}

// A daemon killed mid-task leaves the read-only module cache behind, and a
// rerun of the same task has to reset that env root.
func TestClaimEnvRootResetsCrashLeftoverTaskCache(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root ignores directory write permission")
	}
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
	mod := filepath.Join(cacheDir, "go-mod", "m@v1")
	writeCacheSeed(t, filepath.Join(mod, "m.go"), 6, 0o444)
	if err := os.Chmod(mod, 0o555); err != nil {
		t.Fatalf("chmod: %v", err)
	}
	t.Cleanup(func() { _ = os.Chmod(mod, 0o755) })

	next, err := ClaimEnvRoot(params)
	if err != nil {
		t.Fatalf("claim after crash: %v", err)
	}
	defer next.Release()
	if _, err := os.Lstat(cacheDir); !os.IsNotExist(err) {
		t.Errorf("task cache survived the reset (err = %v)", err)
	}
}
