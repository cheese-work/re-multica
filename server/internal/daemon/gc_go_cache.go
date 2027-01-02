package daemon

import (
	"context"
	"errors"
	"io"
	"io/fs"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"syscall"
	"time"

	"github.com/multica-ai/multica/server/internal/cli"
)

// goCacheMinIdle is how long an entry must go unused before the daemon may
// evict it. The Go toolchain refreshes an entry's mtime when a build uses it,
// at most once an hour. The idle window reduces eviction of recently used entries.
const goCacheMinIdle = 2 * time.Hour

// resolveTaskGoCacheDir returns the Go build cache that task processes are
// pointed at, or "" to leave GOCACHE alone.
//
// The toolchain's own cache has no size limit: it drops an entry only after
// five days without use. Concurrent tasks that each compile a different
// revision of a large module write far more than a disk holds in five days
// (MUL-12136). Tasks therefore share a cache the daemon owns and can cap,
// which also keeps the daemon from ever deleting from the user's own cache.
func resolveTaskGoCacheDir(cfg Config, logger *slog.Logger) string {
	if !cfg.GCEnabled || cfg.GCGoCacheMaxBytes <= 0 || userConfiguredGoCache() {
		return ""
	}
	base, err := cli.ProfileDir("")
	if err != nil {
		return ""
	}
	dir := filepath.Join(base, "cache", "go-build")
	// The toolchain exits when it cannot create GOCACHE, so a directory the
	// daemon cannot create must not reach a task.
	if err := os.MkdirAll(dir, 0o755); err != nil {
		if logger != nil {
			logger.Warn("gc: task go build cache unavailable; tasks keep the default GOCACHE", "error", err)
		}
		return ""
	}
	return dir
}

// userConfiguredGoCache reports whether the daemon's user chose a build cache
// themselves, through the environment or through `go env -w`. Either is left
// in charge: an injected GOCACHE would silently override the second.
func userConfiguredGoCache() bool {
	return strings.TrimSpace(os.Getenv("GOCACHE")) != "" || goEnvFileSets(taskGoEnvFile(nil), "GOCACHE")
}

// taskGoEnvFile resolves Go's user configuration against the final task env.
func taskGoEnvFile(env map[string]string) string {
	lookup := func(key string) string {
		if value, ok := env[key]; ok {
			return value
		}
		if runtime.GOOS == "windows" {
			for name, value := range env {
				if strings.EqualFold(name, key) {
					return value
				}
			}
		}
		return os.Getenv(key)
	}
	if path := lookup("GOENV"); path != "" {
		return path
	}
	var dir string
	switch runtime.GOOS {
	case "windows":
		dir = lookup("AppData")
	case "darwin", "ios":
		if home := lookup("HOME"); home != "" {
			dir = filepath.Join(home, "Library", "Application Support")
		}
	case "plan9":
		if home := lookup("home"); home != "" {
			dir = filepath.Join(home, "lib")
		}
	default:
		dir = lookup("XDG_CONFIG_HOME")
		if dir == "" {
			if home := lookup("HOME"); home != "" {
				dir = filepath.Join(home, ".config")
			}
		}
	}
	if dir == "" {
		return "off"
	}
	return filepath.Join(dir, "go", "env")
}

func goEnvFileSets(path, key string) bool {
	if path == "off" {
		return false
	}
	// GOENV can come from custom_env. Only read a small regular file and
	// preserve the user's setting when the file cannot be inspected safely.
	const maxGoEnvBytes = 1 << 20
	before, err := os.Stat(path)
	if err != nil {
		return !errors.Is(err, fs.ErrNotExist)
	}
	if !before.Mode().IsRegular() || before.Size() > maxGoEnvBytes {
		return true
	}
	file, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NONBLOCK, 0)
	if err != nil {
		return true
	}
	defer file.Close()
	after, err := file.Stat()
	if err != nil || !os.SameFile(before, after) {
		return true
	}
	data, err := io.ReadAll(io.LimitReader(file, maxGoEnvBytes+1))
	if err != nil || len(data) > maxGoEnvBytes {
		return true
	}
	for line := range strings.SplitSeq(string(data), "\n") {
		if strings.HasPrefix(strings.TrimSpace(line), key+"=") {
			return true
		}
	}
	return false
}

func setSharedGoBuildFlags(env map[string]string) {
	if _, set := os.LookupEnv("GOFLAGS"); set {
		return
	}
	for key := range env {
		if key == "GOFLAGS" || (runtime.GOOS == "windows" && strings.EqualFold(key, "GOFLAGS")) {
			return
		}
	}
	path := taskGoEnvFile(env)
	// A relative GOENV can resolve differently in the task or its shell.
	if path == "off" || (filepath.IsAbs(path) && !goEnvFileSets(path, "GOFLAGS")) {
		env["GOFLAGS"] = "-trimpath"
	}
}

// goCacheEntry is one evictable unit of a Go build cache: an action or output
// file, or the directory holding an executable cached by `go run`.
type goCacheEntry struct {
	path       string
	size       int64
	modTime    time.Time
	executable bool
}

// scanGoBuildCache lists the entries of a Go build cache and their total size.
// It reads only the layout the toolchain writes — <2 hex digits>/<id>-a and
// <id>-d — so pointing it at any other directory finds nothing to evict.
func scanGoBuildCache(dir string) ([]goCacheEntry, int64) {
	shards, err := os.ReadDir(dir)
	if err != nil {
		return nil, 0
	}
	var entries []goCacheEntry
	var total int64
	for _, shard := range shards {
		if !shard.IsDir() || !isGoCacheShard(shard.Name()) {
			continue
		}
		shardDir := filepath.Join(dir, shard.Name())
		items, err := os.ReadDir(shardDir)
		if err != nil {
			continue
		}
		for _, item := range items {
			name := item.Name()
			if !strings.HasSuffix(name, "-a") && !strings.HasSuffix(name, "-d") {
				continue
			}
			info, err := item.Info()
			if err != nil {
				continue
			}
			entry := goCacheEntry{path: filepath.Join(shardDir, name), modTime: info.ModTime()}
			switch {
			case info.IsDir():
				entry.executable = true
				entry.size, entry.modTime = goCacheExecutableUsage(entry.path, info.ModTime())
			case info.Mode().IsRegular():
				entry.size = info.Size()
			default:
				continue
			}
			entries = append(entries, entry)
			total += entry.size
		}
	}
	return entries, total
}

func isGoCacheShard(name string) bool {
	if len(name) != 2 {
		return false
	}
	for _, c := range name {
		if (c < '0' || c > '9') && (c < 'a' || c > 'f') {
			return false
		}
	}
	return true
}

// goCacheExecutableUsage returns the size of a cached executable's directory
// and the most recent use of anything in it.
func goCacheExecutableUsage(dir string, newest time.Time) (int64, time.Time) {
	var size int64
	_ = filepath.WalkDir(dir, func(_ string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return nil
		}
		info, err := d.Info()
		if err != nil {
			return nil
		}
		size += info.Size()
		if info.ModTime().After(newest) {
			newest = info.ModTime()
		}
		return nil
	})
	return size, newest
}

type goCachePruneResult struct {
	removed        int
	freedBytes     int64
	remainingBytes int64
	skippedInUse   int
	skippedRecent  int
	removeFailures int
}

// pruneGoBuildCache evicts the least recently used entries of the cache at dir
// until it holds at most maxBytes and, when extraBytes is positive, until that
// much has been freed. Entries used within minIdle are never evicted, so the
// cache can stay above the target while builds are busy.
// executableInUse reports whether a process is running a cached executable;
// those are skipped, and so is every executable when it cannot tell.
func pruneGoBuildCache(dir string, maxBytes, extraBytes int64, minIdle time.Duration, now time.Time, executableInUse func(dir string) bool) goCachePruneResult {
	entries, total := scanGoBuildCache(dir)
	result := goCachePruneResult{remainingBytes: total}
	targetBytes := maxBytes
	if extraBytes > 0 {
		targetBytes = max(min(maxBytes, total-extraBytes), 0)
	}
	if total <= targetBytes {
		return result
	}
	sort.Slice(entries, func(i, j int) bool {
		if !entries[i].modTime.Equal(entries[j].modTime) {
			return entries[i].modTime.Before(entries[j].modTime)
		}
		return entries[i].path < entries[j].path
	})
	for i, entry := range entries {
		if result.remainingBytes <= targetBytes {
			break
		}
		if now.Sub(entry.modTime) < minIdle {
			result.skippedRecent = len(entries) - i
			break
		}
		if entry.executable {
			if executableInUse == nil || executableInUse(entry.path) {
				result.skippedInUse++
				continue
			}
			if err := os.RemoveAll(entry.path); err != nil {
				result.removeFailures++
				continue
			}
		} else {
			info, err := os.Lstat(entry.path)
			if err != nil || !info.Mode().IsRegular() {
				result.removeFailures++
				continue
			}
			if now.Sub(info.ModTime()) < minIdle {
				result.skippedRecent++
				continue
			}
			if err := os.Remove(entry.path); err != nil {
				result.removeFailures++
				continue
			}
		}
		result.removed++
		result.freedBytes += entry.size
		result.remainingBytes -= entry.size
	}
	return result
}

// errProcessListUnavailable means the running processes could not be listed,
// so nothing can be said about which executables are in use.
var errProcessListUnavailable = errors.New("process list unavailable")

// runningCommandLines returns the command line of every running process.
func runningCommandLines(ctx context.Context) ([]string, error) {
	if runtime.GOOS == "windows" {
		return nil, errProcessListUnavailable
	}
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, "ps", "-A", "-ww", "-o", "args=").Output()
	if err != nil {
		return nil, errProcessListUnavailable
	}
	return strings.Split(string(out), "\n"), nil
}

// goCacheLoop bounds cache growth even if a workspace sweep is still running.
func (d *Daemon) goCacheLoop(ctx context.Context) {
	if !d.cfg.GCEnabled || d.goCacheDir == "" {
		return
	}
	ticker := time.NewTicker(5 * time.Minute)
	defer ticker.Stop()
	for {
		d.pruneTaskGoCacheWithTarget(ctx, &gcStats{}, func() int64 {
			if free, total, ok := d.diskSpace(); ok {
				return max(0, d.diskPressureTarget(total)-free)
			}
			return 0
		})
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

// pruneTaskGoCache holds the task Go build cache to its configured size.
// extraBytes asks it to free that much beyond what the cap alone requires,
// which is how a low disk reclaims regenerable build output first.
func (d *Daemon) pruneTaskGoCache(ctx context.Context, extraBytes int64, stats *gcStats) {
	d.pruneTaskGoCacheWithTarget(ctx, stats, func() int64 { return extraBytes })
}

// Sample the target after acquiring the lock so two queued trims cannot both
// reclaim the same low-disk shortfall.
func (d *Daemon) pruneTaskGoCacheWithTarget(ctx context.Context, stats *gcStats, shortfall func() int64) {
	if d.goCacheDir == "" {
		return
	}
	d.goCacheMu.Lock()
	defer d.goCacheMu.Unlock()
	if ctx.Err() != nil {
		return
	}
	// Listed once, and only when an executable is actually up for eviction.
	var commandLines []string
	var listErr error
	listed := false
	executableInUse := func(dir string) bool {
		if !listed {
			commandLines, listErr = runningCommandLines(ctx)
			listed = true
		}
		if listErr != nil {
			return true
		}
		prefix := dir + string(os.PathSeparator)
		for _, line := range commandLines {
			if strings.Contains(line, prefix) {
				return true
			}
		}
		return false
	}
	result := pruneGoBuildCache(d.goCacheDir, d.cfg.GCGoCacheMaxBytes, shortfall(), goCacheMinIdle, time.Now(), executableInUse)
	if result.remainingBytes > d.cfg.GCGoCacheMaxBytes {
		d.logger.Warn("gc: go build cache remains over cap",
			"bytes_remaining", result.remainingBytes,
			"max_bytes", d.cfg.GCGoCacheMaxBytes,
			"skipped_recent_entries", result.skippedRecent,
			"skipped_running_executables", result.skippedInUse,
			"remove_failures", result.removeFailures,
		)
	}
	if result.removed == 0 {
		return
	}
	d.diskGCReclaimed.Add(result.freedBytes)
	stats.goCacheEntriesReclaimed += result.removed
	stats.bytesReclaimed += result.freedBytes
	d.logger.Info("gc: go build cache trimmed",
		"removed", result.removed,
		"bytes_reclaimed", result.freedBytes,
		"bytes_remaining", result.remainingBytes,
		"skipped_running_executables", result.skippedInUse,
		"max_bytes", d.cfg.GCGoCacheMaxBytes,
	)
}
