package daemon

import (
	"context"
	"io"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

// isolateSharedCacheEnv points HOME at an empty directory and clears every
// variable that moves a tool cache, so a test never reads the host's caches.
func isolateSharedCacheEnv(t *testing.T) string {
	t.Helper()
	home := t.TempDir()
	t.Setenv("HOME", home)
	for _, name := range []string{
		"GOCACHE", "GOMODCACHE", "GOPATH", "npm_config_cache", "NPM_CONFIG_CACHE",
		"pnpm_config_store_dir", "npm_config_store_dir", "NPM_CONFIG_STORE_DIR", "PNPM_HOME",
		"XDG_CACHE_HOME", "XDG_DATA_HOME", "UV_CACHE_DIR", "GRADLE_USER_HOME",
	} {
		t.Setenv(name, "")
	}
	return home
}

func writeCacheFile(t *testing.T, path string, size int, modTime time.Time) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, make([]byte, size), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(path, modTime, modTime); err != nil {
		t.Fatal(err)
	}
}

func dryRunSharedCaches(ctx context.Context, t *testing.T, dryRun bool) []SharedCache {
	t.Helper()
	d := &Daemon{
		cfg:    Config{WorkspacesRoot: t.TempDir()},
		logger: slog.New(slog.NewTextHandler(io.Discard, nil)),
	}
	return d.RunManualGC(ctx, ManualGCOptions{DryRun: dryRun, ArtifactsOnly: true}).SharedCaches
}

func TestManualGCDryRunReportsSharedCaches(t *testing.T) {
	home := isolateSharedCacheEnv(t)
	older := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	newer := older.Add(time.Hour)

	// The override wins over the default, which also exists here.
	t.Setenv("GOCACHE", filepath.Join(home, "custom-go"))
	writeCacheFile(t, filepath.Join(home, "custom-go", "aa", "one"), 100, older)
	writeCacheFile(t, filepath.Join(home, "custom-go", "bb", "two"), 20, newer)
	writeCacheFile(t, filepath.Join(home, ".cache", "go-build", "ignored"), 999, newer)
	// A cache root that is a link to another disk is still measured.
	writeCacheFile(t, filepath.Join(home, "disk", "npm", "_cacache", "pkg"), 7, older)
	writeCacheFile(t, filepath.Join(home, "disk", "npm", "_npx", "tool"), 500, newer) // npm cache clean keeps it
	if err := os.Symlink(filepath.Join(home, "disk", "npm"), filepath.Join(home, ".npm")); err != nil {
		t.Fatal(err)
	}

	got := dryRunSharedCaches(context.Background(), t, true)

	// Go modules, pnpm, uv and Gradle have no folder, so they are skipped.
	want := []SharedCache{
		{Name: "Go build cache", Path: "~/custom-go", Bytes: 120, LastWrite: newer, PruneCommand: "GOCACHE=~/custom-go go clean -cache"},
		{Name: "npm", Path: "~/.npm/_cacache", Bytes: 7, LastWrite: older, PruneCommand: "npm_config_cache=~/.npm npm cache clean --force"},
	}
	if len(got) != len(want) {
		t.Fatalf("shared caches = %+v, want %+v", got, want)
	}
	for i := range want {
		if !got[i].LastWrite.Equal(want[i].LastWrite) {
			t.Errorf("%s last write = %v, want %v", want[i].Name, got[i].LastWrite, want[i].LastWrite)
		}
		got[i].LastWrite = want[i].LastWrite
		if got[i] != want[i] {
			t.Errorf("cache %d = %+v, want %+v", i, got[i], want[i])
		}
	}
	if _, err := os.Stat(filepath.Join(home, "custom-go", "aa", "one")); err != nil {
		t.Fatalf("dry run removed a cache file: %v", err)
	}
	if applied := dryRunSharedCaches(context.Background(), t, false); len(applied) != 0 {
		t.Fatalf("apply run scanned shared caches: %+v", applied)
	}
}

// stopAfter is a context that expires after a fixed number of Err checks, which
// stops a walk part way without depending on the clock.
type stopAfter struct {
	context.Context
	checks int
}

func (c *stopAfter) Err() error {
	if c.checks--; c.checks < 0 {
		return context.DeadlineExceeded
	}
	return nil
}

func TestSharedCacheStoppedScanIsPartial(t *testing.T) {
	home := isolateSharedCacheEnv(t)
	for _, name := range []string{"a", "b", "c", "d"} {
		writeCacheFile(t, filepath.Join(home, ".npm", "_cacache", name), 10, time.Now())
	}

	// Checks: the root, then files a and b.
	got := scanSharedCaches(&stopAfter{Context: context.Background(), checks: 3}, "linux", home, os.Getenv)

	if len(got) != 1 || !got[0].Partial || got[0].Bytes != 20 {
		t.Fatalf("stopped scan = %+v, want one partial cache of 20 bytes", got)
	}
	full := scanSharedCaches(context.Background(), "linux", home, os.Getenv)
	if len(full) != 1 || full[0].Partial || full[0].Bytes != 40 {
		t.Fatalf("complete scan = %+v, want 40 bytes, not partial", full)
	}
}

func TestSharedCacheLocations(t *testing.T) {
	const home = "/home/someone"
	for _, tc := range []struct {
		name, goos string
		env        map[string]string
		want       []string
	}{
		{name: "linux defaults", goos: "linux", want: []string{
			".cache/go-build", "go/pkg/mod", ".npm/_cacache", ".local/share/pnpm/store", ".cache/uv", ".gradle/caches",
		}},
		{name: "macOS defaults", goos: "darwin", want: []string{
			"Library/Caches/go-build", "go/pkg/mod", ".npm/_cacache", "Library/pnpm/store", ".cache/uv", ".gradle/caches",
		}},
		{name: "tool variables", goos: "linux", env: map[string]string{
			"GOCACHE": "/e/go", "GOPATH": "/e/gopath:/other", "npm_config_cache": "/e/npm",
			"PNPM_HOME": "/e/pnpm", "UV_CACHE_DIR": "/e/uv", "GRADLE_USER_HOME": "/e/gradle",
		}, want: []string{"/e/go", "/e/gopath/pkg/mod", "/e/npm/_cacache", "/e/pnpm/store", "/e/uv", "/e/gradle/caches"}},
		{name: "XDG and explicit dirs", goos: "linux", env: map[string]string{
			"XDG_CACHE_HOME": "/x/cache", "XDG_DATA_HOME": "/x/data", "GOMODCACHE": "/e/mod",
		}, want: []string{"/x/cache/go-build", "/e/mod", ".npm/_cacache", "/x/data/pnpm/store", "/x/cache/uv", ".gradle/caches"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := sharedCacheLocations(tc.goos, home, func(name string) string { return tc.env[name] })
			if len(got) != len(tc.want) {
				t.Fatalf("got %d locations, want %d: %+v", len(got), len(tc.want), got)
			}
			for i, want := range tc.want {
				if !filepath.IsAbs(want) {
					want = filepath.Join(home, want)
				}
				if got[i].Path != filepath.FromSlash(want) {
					t.Errorf("%s = %q, want %q", got[i].Name, got[i].Path, want)
				}
			}
		})
	}
}

func TestSharedCachePathsHideFoldersOutsideHome(t *testing.T) {
	const home = "/home/someone"
	for path, want := range map[string]string{
		home:                   "~",
		home + "/.npm":         "~/.npm",
		home + "2/.npm":        "custom location",
		"/var/home/someone/go": "custom location",
		"/srv/someone-cache":   "custom location",
	} {
		if got := displayCachePath(path, home); got != want {
			t.Errorf("displayCachePath(%q) = %q, want %q", path, got, want)
		}
	}
}

// A folder name can hold a user or project name, so no part of it is shown.
func TestSharedCacheOutsideHomeHasNoPathOrCommand(t *testing.T) {
	home := isolateSharedCacheEnv(t)
	outside := filepath.Join(t.TempDir(), "someone-cache")
	t.Setenv("GOCACHE", outside)
	writeCacheFile(t, filepath.Join(outside, "f"), 7, time.Now())

	got := scanSharedCaches(context.Background(), "linux", home, os.Getenv)
	if len(got) != 1 || got[0].Path != "custom location" || got[0].PruneCommand != "" || got[0].Bytes != 7 {
		t.Fatalf("caches = %+v, want 7 bytes in a custom location without a command", got)
	}
}

// Only npm has a _cacache folder that its command adds itself. Stripping it for
// another tool would aim the command at the parent folder.
func TestSharedCachePruneCommandKeepsCacacheOfOtherTools(t *testing.T) {
	home := isolateSharedCacheEnv(t)
	dir := filepath.Join(home, "build", "_cacache")
	t.Setenv("GOMODCACHE", dir)
	writeCacheFile(t, filepath.Join(dir, "f"), 1, time.Now())

	got := scanSharedCaches(context.Background(), "linux", home, os.Getenv)
	const want = "GOMODCACHE=~/build/_cacache go clean -modcache"
	if len(got) != 1 || got[0].PruneCommand != want {
		t.Fatalf("caches = %+v, want command %q", got, want)
	}
}

// The owner runs a prune command in their own shell, whose settings can differ
// from the daemon's. It must still act on the folder the report shows.
func TestSharedCachePruneCommandsActOnTheShownFolder(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the commands are for a POSIX shell")
	}
	home := isolateSharedCacheEnv(t)
	odd := filepath.Join(home, "it's a $HOME cache")
	t.Setenv("GOCACHE", filepath.Join(odd, "go"))
	t.Setenv("npm_config_cache", filepath.Join(odd, "npm"))
	t.Setenv("PNPM_HOME", filepath.Join(home, "pnpm"))
	want := map[string]string{
		"Go build cache": filepath.Join(odd, "go"),
		"Go modules":     filepath.Join(home, "go", "pkg", "mod"),
		"npm":            filepath.Join(odd, "npm"), // the tool adds _cacache itself
		"pnpm store":     filepath.Join(home, "pnpm", "store"),
		"uv":             filepath.Join(home, ".cache", "uv"),
	}
	for name, dir := range want {
		if name == "npm" {
			dir = filepath.Join(dir, "_cacache")
		}
		writeCacheFile(t, filepath.Join(dir, "f"), 1, time.Now())
	}
	caches := scanSharedCaches(context.Background(), "linux", home, os.Getenv)
	if len(caches) != len(want) {
		t.Fatalf("caches = %+v, want %d", caches, len(want))
	}

	bin := t.TempDir()
	for tool, folder := range map[string]string{
		"go":   `case "$2" in -cache) echo "$GOCACHE";; *) echo "$GOMODCACHE";; esac`,
		"npm":  `echo "$npm_config_cache"`,
		"pnpm": `while [ "$1" != --store-dir ]; do shift || exit 1; done; echo "$2"`,
		"uv":   `echo "$UV_CACHE_DIR"`,
	} {
		if err := os.WriteFile(filepath.Join(bin, tool), []byte("#!/bin/sh\n"+folder+"\n"), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	for _, cache := range caches {
		cmd := exec.Command("/bin/sh", "-c", cache.PruneCommand)
		cmd.Env = []string{"PATH=" + bin, "HOME=" + home, "GOCACHE=/other", "GOMODCACHE=/other", "npm_config_cache=/other", "UV_CACHE_DIR=/other"}
		out, err := cmd.CombinedOutput()
		if got := strings.TrimSpace(string(out)); err != nil || got != want[cache.Name] {
			t.Errorf("%s: %q acted on %q (%v), want %q", cache.Name, cache.PruneCommand, got, err, want[cache.Name])
		}
		if strings.Contains(cache.PruneCommand, home) {
			t.Errorf("%s: %q shows the home folder", cache.Name, cache.PruneCommand)
		}
	}
}
