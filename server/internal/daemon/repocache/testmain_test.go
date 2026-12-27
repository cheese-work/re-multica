package repocache

import (
	"context"
	"os"
	"testing"
)

// Tests build bare repositories by hand in temporary directories.
func TestMain(m *testing.M) {
	cacheRoots.Store(os.TempDir(), struct{}{})
	// Git's detached maintenance packs a source repository's objects while the
	// daemon's clone is still copying them, and the clone fails.
	os.Setenv("GIT_CONFIG_COUNT", "2")
	os.Setenv("GIT_CONFIG_KEY_0", "maintenance.auto")
	os.Setenv("GIT_CONFIG_VALUE_0", "false")
	os.Setenv("GIT_CONFIG_KEY_1", "gc.auto")
	os.Setenv("GIT_CONFIG_VALUE_1", "0")
	os.Exit(m.Run())
}

// plainGit runs Git as an agent or a user would, without the daemon's guard.
func plainGit(args ...string) ([]byte, error) {
	return newGitCommandContext(context.Background(), args...).CombinedOutput()
}
