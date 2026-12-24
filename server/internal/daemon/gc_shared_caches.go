package daemon

import (
	"cmp"
	"context"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

// sharedCacheScanTimeout bounds one scan of all shared caches. They are walked
// in parallel, so a huge cache does not use up the time of the others.
const sharedCacheScanTimeout = 10 * time.Second

// SharedCache describes a tool cache that runs fill and that the daemon never
// cleans. It is reported by a dry run so the owner can prune it.
type SharedCache struct {
	Name    string `json:"name"`
	Path    string `json:"path"`
	Bytes   int64  `json:"bytes"`
	Partial bool   `json:"partial,omitempty"` // Bytes and LastUsed are lower bounds
	// LastUsed is the newest file write: access times are unreliable.
	LastUsed     time.Time `json:"last_used,omitzero"`
	PruneCommand string    `json:"prune_command,omitempty"`
}

// sharedCacheLocations returns where each tool keeps its cache: the tool's own
// environment variables first, then its Linux or macOS default.
func sharedCacheLocations(goos, home string, getenv func(string) string) []SharedCache {
	env := func(names ...string) string {
		for _, name := range names {
			if value := getenv(name); value != "" {
				return value
			}
		}
		return ""
	}
	// An empty home leaves these relative, and relative paths are skipped.
	xdgCache := env("XDG_CACHE_HOME")
	if !filepath.IsAbs(xdgCache) {
		xdgCache = filepath.Join(home, ".cache")
	}
	goCache := filepath.Join(xdgCache, "go-build")
	pnpmStore := filepath.Join(home, ".local", "share", "pnpm", "store")
	uvCache := filepath.Join(xdgCache, "uv")
	if goos == "darwin" {
		goCache = filepath.Join(home, "Library", "Caches", "go-build")
		pnpmStore = filepath.Join(home, "Library", "pnpm", "store")
		// uv keeps using its old macOS folder while that folder exists.
		old := filepath.Join(home, "Library", "Caches", "uv")
		if _, err := os.Stat(old); err == nil {
			uvCache = old
		}
	}
	if dir := env("XDG_DATA_HOME"); dir != "" {
		pnpmStore = filepath.Join(dir, "pnpm", "store")
	}
	if dir := env("PNPM_HOME"); dir != "" {
		pnpmStore = filepath.Join(dir, "store")
	}
	gopath := filepath.Join(home, "go")
	if list := filepath.SplitList(env("GOPATH")); len(list) > 0 {
		gopath = list[0]
	}

	return []SharedCache{
		{Name: "Go build cache", PruneCommand: "go clean -cache",
			Path: cmp.Or(env("GOCACHE"), goCache)},
		{Name: "Go modules", PruneCommand: "go clean -modcache",
			Path: cmp.Or(env("GOMODCACHE"), filepath.Join(gopath, "pkg", "mod"))},
		{Name: "npm", PruneCommand: "npm cache clean --force",
			Path: cmp.Or(env("npm_config_cache", "NPM_CONFIG_CACHE"), filepath.Join(home, ".npm"))},
		{Name: "pnpm store", PruneCommand: "pnpm store prune",
			Path: cmp.Or(env("pnpm_config_store_dir", "npm_config_store_dir", "NPM_CONFIG_STORE_DIR"), pnpmStore)},
		{Name: "uv", PruneCommand: "uv cache prune",
			Path: cmp.Or(env("UV_CACHE_DIR"), uvCache)},
		// Gradle has no prune command; it expires unused entries on its own.
		{Name: "Gradle",
			Path: filepath.Join(cmp.Or(env("GRADLE_USER_HOME"), filepath.Join(home, ".gradle")), "caches")},
	}
}

// scanSharedCaches sizes every shared cache that exists. It only reads.
// Relative and disabled ("off") settings name no folder and are skipped.
func scanSharedCaches(ctx context.Context, goos, home string, getenv func(string) string) []SharedCache {
	var found []SharedCache
	var roots []string
	for _, cache := range sharedCacheLocations(goos, home, getenv) {
		if !filepath.IsAbs(cache.Path) {
			continue
		}
		// WalkDir does not enter a root that is a link, so resolve it first.
		root, err := filepath.EvalSymlinks(cache.Path)
		if err != nil {
			continue
		}
		if info, err := os.Stat(root); err != nil || !info.IsDir() {
			continue
		}
		cache.Path = displayCachePath(cache.Path, home)
		found = append(found, cache)
		roots = append(roots, root)
	}

	var wg sync.WaitGroup
	for i := range found {
		wg.Go(func() { measureSharedCache(ctx, roots[i], &found[i]) })
	}
	wg.Wait()
	return found
}

func measureSharedCache(ctx context.Context, root string, cache *SharedCache) {
	err := filepath.WalkDir(root, func(_ string, entry fs.DirEntry, err error) error {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if err != nil {
			cache.Partial = true // unreadable folder
			return nil
		}
		if !entry.Type().IsRegular() {
			return nil
		}
		info, err := entry.Info()
		if err != nil {
			return nil // removed during the scan
		}
		cache.Bytes += info.Size()
		if info.ModTime().After(cache.LastUsed) {
			cache.LastUsed = info.ModTime()
		}
		return nil
	})
	cache.Partial = cache.Partial || err != nil
}

// displayCachePath writes the home folder as "~" and hides the user name in
// paths outside it, so a report can be shared.
func displayCachePath(path, home string) string {
	if isPathWithin(home, path) {
		rel, _ := filepath.Rel(home, path)
		return filepath.ToSlash(filepath.Join("~", rel))
	}
	parts := strings.Split(filepath.ToSlash(path), "/")
	for i, part := range parts {
		if part == filepath.Base(home) {
			parts[i] = "<user>"
		}
	}
	return strings.Join(parts, "/")
}
