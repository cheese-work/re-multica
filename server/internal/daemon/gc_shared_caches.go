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
	"unicode"
)

// sharedCacheScanTimeout bounds one scan of all shared caches. They are walked
// in parallel, so a huge cache does not use up the time of the others.
const sharedCacheScanTimeout = 10 * time.Second

// CustomCacheLocation replaces the path of a cache outside the home folder.
const CustomCacheLocation = "custom location"

// SharedCache describes a tool cache that runs fill and that the daemon never
// cleans. It is reported by a dry run so the owner can prune it.
type SharedCache struct {
	Name    string `json:"name"`
	Path    string `json:"path"`
	Bytes   int64  `json:"bytes"`
	Partial bool   `json:"partial,omitempty"` // Bytes and LastWrite are lower bounds
	// LastWrite is the newest file write: access times are unreliable.
	LastWrite time.Time `json:"last_write,omitzero"`
	// PruneCommand names the folder in Path, because the owner's shell can have
	// other settings than the daemon. It is for a POSIX shell, and empty for a
	// CustomCacheLocation.
	PruneCommand string `json:"prune_command,omitempty"`
}

// sharedCacheLocations returns where each tool keeps its cache: the tool's own
// environment variables first, then its Linux or macOS default. "%s" in a prune
// command stands for the folder.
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
		{Name: "Go build cache", PruneCommand: "GOCACHE=%s go clean -cache",
			Path: cmp.Or(env("GOCACHE"), goCache)},
		{Name: "Go modules", PruneCommand: "GOMODCACHE=%s go clean -modcache",
			Path: cmp.Or(env("GOMODCACHE"), filepath.Join(gopath, "pkg", "mod"))},
		// npm cleans only _cacache in its cache folder.
		{Name: "npm", PruneCommand: "npm_config_cache=%s npm cache clean --force",
			Path: filepath.Join(cmp.Or(env("npm_config_cache", "NPM_CONFIG_CACHE"), filepath.Join(home, ".npm")), "_cacache")},
		{Name: "pnpm store", PruneCommand: "pnpm store prune --store-dir %s",
			Path: cmp.Or(env("pnpm_config_store_dir", "npm_config_store_dir", "NPM_CONFIG_STORE_DIR"), pnpmStore)},
		{Name: "uv", PruneCommand: "UV_CACHE_DIR=%s uv cache prune",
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
		if cache.Path == CustomCacheLocation {
			cache.PruneCommand = ""
		} else {
			folder := cache.Path
			if cache.Name == "npm" { // npm adds _cacache itself
				folder = strings.TrimSuffix(folder, "/_cacache")
			}
			cache.PruneCommand = strings.Replace(cache.PruneCommand, "%s", shellPath(folder), 1)
		}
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
		if info.ModTime().After(cache.LastWrite) {
			cache.LastWrite = info.ModTime()
		}
		return nil
	})
	cache.Partial = cache.Partial || err != nil
}

// shellPath quotes a display path for a POSIX shell, which expands only an
// unquoted "~/".
func shellPath(path string) string {
	rest, inHome := strings.CutPrefix(path, "~/")
	if strings.ContainsFunc(rest, func(r rune) bool {
		return !unicode.IsLetter(r) && !unicode.IsDigit(r) && !strings.ContainsRune("/._-+@", r)
	}) {
		rest = "'" + strings.ReplaceAll(rest, "'", `'\''`) + "'"
	}
	if inHome {
		return "~/" + rest
	}
	return rest
}

// displayCachePath writes the home folder as "~". A path outside it is not
// shown at all, because any part of it can name a user or a project.
func displayCachePath(path, home string) string {
	if !isPathWithin(home, path) {
		return CustomCacheLocation
	}
	rel, _ := filepath.Rel(home, path)
	return filepath.ToSlash(filepath.Join("~", rel))
}
