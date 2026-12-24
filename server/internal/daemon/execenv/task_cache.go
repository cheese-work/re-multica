package execenv

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
)

// TaskCacheDirName is the per-task cache directory created under a task's env
// root when the daemon runs with MULTICA_TASK_CACHE_ISOLATION enabled. Tool
// caches the agent fills during the run (Go, npm, Gradle, pip, XDG) land here
// instead of in the daemon user's shared host cache dirs, and the daemon
// purges it when the run ends.
const TaskCacheDirName = "task-cache"

// taskCacheEnvSubdirs maps each redirected cache variable to its subdirectory
// of the task cache dir ("" = the cache dir itself).
var taskCacheEnvSubdirs = []struct{ key, sub string }{
	{"XDG_CACHE_HOME", ""},
	{"GOCACHE", "go-build"},
	{"GOMODCACHE", "go-mod"},
	{"npm_config_cache", "npm"},
	{"GRADLE_USER_HOME", "gradle"},
	{"PIP_CACHE_DIR", "pip"},
}

// TaskCacheEnv returns the child env entries that point tool caches at dir.
// A variable the agent's custom_env already sets — compared without regard to
// letter case, since npm and Windows both read env names case-insensitively —
// is left out so the user's choice wins.
func TaskCacheEnv(dir string, customEnv map[string]string) map[string]string {
	out := make(map[string]string, len(taskCacheEnvSubdirs))
	for _, e := range taskCacheEnvSubdirs {
		if customEnvHasKey(customEnv, e.key) {
			continue
		}
		out[e.key] = filepath.Join(dir, e.sub)
	}
	return out
}

func customEnvHasKey(customEnv map[string]string, key string) bool {
	for k := range customEnv {
		if strings.EqualFold(k, key) {
			return true
		}
	}
	return false
}

// PurgeTaskCacheDir removes dir and everything in it, and reports how many
// bytes of regular files it held.
//
// Two things make this more than os.RemoveAll:
//
//   - Go's module cache is written read-only (0444 files in 0555 dirs), and
//     unlinking needs write permission on the parent, so every directory is
//     made owner-writable first.
//   - The agent controls the tree, so nothing may follow a link out of it. The
//     walk and the chmods go through an os.Root opened on dir, which refuses
//     any path that resolves outside it; symlink entries are never descended
//     into or counted; and a link planted in place of dir itself is removed as
//     a link. os.RemoveAll does not follow links either.
func PurgeTaskCacheDir(dir string) (reclaimed int64, err error) {
	info, err := os.Lstat(dir)
	if errors.Is(err, os.ErrNotExist) {
		return 0, nil
	}
	if err != nil {
		return 0, err
	}
	if !info.IsDir() {
		return 0, os.Remove(dir)
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		return 0, err
	}
	// Best effort: an entry that cannot be read or chmodded here is reported
	// by RemoveAll below if it ends up blocking the removal.
	_ = fs.WalkDir(root.FS(), ".", func(path string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return nil
		}
		if d.IsDir() {
			_ = root.Chmod(path, 0o700)
			return nil
		}
		if d.Type().IsRegular() {
			if fi, err := d.Info(); err == nil {
				reclaimed += fi.Size()
			}
		}
		return nil
	})
	root.Close()
	return reclaimed, os.RemoveAll(dir)
}
