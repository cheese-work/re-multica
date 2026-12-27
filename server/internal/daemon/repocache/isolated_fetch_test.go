package repocache

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestIsolatedCheckoutSyncMissingBlobs(t *testing.T) {
	for _, partial := range []bool{true, false} {
		for _, reused := range []bool{true, false} {
			for _, baseOnly := range []bool{false, true} {
				t.Run(fmt.Sprintf("partial=%t/reused=%t/baseOnly=%t", partial, reused, baseOnly), func(t *testing.T) {
					sourceURL := createFilterableTestRepo(t)
					source := strings.TrimPrefix(sourceURL, "file://")
					git := func(path string, args ...string) string {
						t.Helper()
						cmd := exec.Command("git", append([]string{"-C", path}, args...)...)
						cmd.Env = append(os.Environ(), "GIT_AUTHOR_NAME=test", "GIT_AUTHOR_EMAIL=test@test.com", "GIT_COMMITTER_NAME=test", "GIT_COMMITTER_EMAIL=test@test.com")
						out, err := cmd.CombinedOutput()
						if err != nil {
							t.Fatalf("git %v: %s: %v", args, out, err)
						}
						return strings.TrimSpace(string(out))
					}
					cache := New(t.TempDir(), testLogger())
					var bare string
					if partial {
						bare = seedBloblessCache(t, cache, "ws", sourceURL)
					} else {
						if err := cache.Sync("ws", []RepoInfo{{URL: sourceURL}}); err != nil {
							t.Fatal(err)
						}
						bare = cache.Lookup("ws", sourceURL)
					}
					// Production caches do not advertise filtering to local clients.
					if out, err := runGitOutput("-C", bare, "config", "--get", "uploadpack.allowFilter"); err == nil {
						t.Fatalf("cache unexpectedly enables filtering: %s", out)
					}
					baseRef := "refs/remotes/origin/" + git(source, "branch", "--show-current")
					knownRemotes.Store(sourceURL, struct{}{})
					checkout := filepath.Join(t.TempDir(), "checkout")
					create := func() {
						t.Helper()
						tip := git(bare, "rev-parse", baseRef)
						if _, err := createIsolatedCheckout(bare, sourceURL, checkout, "agent/test", baseRef, tip, ""); err != nil {
							t.Fatal(err)
						}
					}
					if reused {
						create()
					}
					if baseOnly {
						// This branch is not imported by the first fetch's remote-tracking
						// or tag refspecs, so only the second fetch can transfer its commit.
						git(source, "checkout", "-b", "base-only")
						baseRef = "refs/heads/base-only"
					}
					const contents = "new blob absent from the checkout and partial cache\n"
					if err := os.WriteFile(filepath.Join(source, "new.txt"), []byte(contents), 0o644); err != nil {
						t.Fatal(err)
					}
					git(source, "add", "new.txt")
					git(source, "commit", "-m", "new content")
					tip := git(source, "rev-parse", "HEAD")
					blob := git(source, "rev-parse", "HEAD:new.txt")
					sourceRef := "HEAD"
					if baseOnly {
						sourceRef = baseRef
					}
					git(bare, "fetch", "--refmap=", "origin", "+"+sourceRef+":"+baseRef)
					if partial {
						// Inspect loose/packed objects without triggering a lazy fetch.
						objects := git(bare, "cat-file", "--batch-all-objects", "--batch-check=%(objectname)")
						if strings.Contains(objects, blob) {
							t.Fatal("test requires a missing blob in cache")
						}
					}
					if reused {
						if err := syncIsolatedCheckoutRefsContext(context.Background(), bare, checkout, baseRef); err != nil {
							t.Fatal(err)
						}
						git(checkout, "checkout", "--detach", tip)
					} else {
						create()
					}
					if got, err := os.ReadFile(filepath.Join(checkout, "new.txt")); err != nil || string(got) != contents {
						t.Fatalf("new file = %q, %v", got, err)
					}
					assertCheckoutIsComplete(t, checkout)
					if got := git(checkout, "remote", "get-url", "origin"); got != sourceURL {
						t.Fatalf("origin changed: %s", got)
					}
					config := git(checkout, "config", "--local", "--get-regexp", "^remote\\.")
					for _, line := range strings.Split(config, "\n") {
						if !strings.HasPrefix(line, "remote.origin.") {
							t.Fatalf("unexpected cache remote config: %s", line)
						}
					}
					// A retry must remain clean and resolve the same base.
					if err := syncIsolatedCheckoutRefsContext(context.Background(), bare, checkout, baseRef); err != nil {
						t.Fatal(err)
					}
					if got := git(checkout, "rev-parse", "FETCH_HEAD"); got != tip {
						t.Fatalf("FETCH_HEAD = %s, want %s", got, tip)
					}
				})
			}
		}
	}
}
