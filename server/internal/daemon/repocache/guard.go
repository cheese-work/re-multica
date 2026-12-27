package repocache

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"sync"

	"github.com/multica-ai/multica/server/internal/daemon/gitguard"
	"github.com/multica-ai/multica/server/internal/util"
)

// cacheRoots and knownRemotes are the daemon's own record of its repositories:
// where the shared clones live and which URLs the daemon was asked for. What a
// checkout says about itself is compared with them.
var (
	cacheRoots   sync.Map // directory -> struct{}
	knownRemotes sync.Map // URL -> struct{}
)

// inCacheRoot reports whether path is a repository, or a place for one, below
// a cache root. A path inside a repository does not count: runs can write parts
// of a clone, so whatever claims to be a repository there may be planted.
//
// Directories are compared by identity, not by name: Windows has short names
// and ignores case.
func inCacheRoot(path string) bool {
	path, err := filepath.Abs(path)
	if err != nil {
		return false
	}
	if path, err = util.ResolveSymlinksBestEffort(path); err != nil {
		return false
	}
	var roots []os.FileInfo
	cacheRoots.Range(func(root, _ any) bool {
		if info, err := os.Stat(root.(string)); err == nil {
			roots = append(roots, info)
		}
		return true
	})
	for path != filepath.Dir(path) {
		path = filepath.Dir(path)
		if info, err := os.Stat(path); err == nil && slices.ContainsFunc(roots, func(root os.FileInfo) bool {
			return os.SameFile(root, info)
		}) {
			return true
		}
		// The sandbox keeps a clone's own HEAD read-only.
		if _, err := os.Lstat(filepath.Join(path, "HEAD")); err == nil {
			return false
		}
	}
	return false
}

func guardOptions(ctx context.Context) gitguard.Options {
	return gitguard.Options{
		Env:            gitEnvForContext(ctx),
		TrustCommonDir: inCacheRoot,
		KnownRemote: func(url string) bool {
			_, ok := knownRemotes.Load(url)
			return ok || inCacheRoot(url)
		},
	}
}

// guardedGitCommand is how this package starts Git. A checkout goes through
// gitguard; any other directory has to be one of the daemon's shared clones.
// The caller runs cmd and then calls finish.
func guardedGitCommand(ctx context.Context, args []string) (cmd *exec.Cmd, finish func() error, err error) {
	finish = func() error { return nil }
	if len(args) < 2 || args[0] != "-C" {
		cmd = newGitCommandContext(ctx, args...)
		if len(args) > 0 && args[0] == "clone" {
			cmd.Env = gitguard.HardenedEnv(cmd.Env)
		}
		return cmd, finish, nil
	}
	dir := args[1]
	if gitguard.IsCheckout(dir) {
		args = args[2:]
		if noLazyFetchFromContext(ctx) {
			args = append([]string{"--no-lazy-fetch"}, args...)
		}
		return gitguard.Command(dir, guardOptions(ctx), args...)
	}
	if !inCacheRoot(dir) {
		return nil, nil, fmt.Errorf("%w: %s is neither a checkout nor a cached repository", gitguard.ErrRefused, dir)
	}
	if err := gitguard.CheckRepository(dir); err != nil {
		return nil, nil, err
	}
	cmd = newGitCommandContext(ctx, args...)
	if slices.Contains(args, "worktree") {
		// Runs Git in the new checkout as well.
		cmd.Env = gitguard.HardenedEnv(cmd.Env)
	}
	return cmd, finish, nil
}

// runGuarded prepares args, hands the command to run, and stores what Git
// changed in the checkout's configuration.
func runGuarded(ctx context.Context, args []string, run func(*exec.Cmd) error) error {
	cmd, finish, err := guardedGitCommand(ctx, args)
	if err != nil {
		return err
	}
	runErr := run(cmd)
	if err := finish(); err != nil {
		return errors.Join(runErr, err)
	}
	return runErr // unwrapped: callers look for *exec.ExitError
}
