package execenv

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"sync"

	"github.com/multica-ai/multica/server/internal/daemon/gitguard"
)

// runWorktrees is the daemon's own record of the worktrees it made for runs:
// path -> gitRoot. A run can write everything in one, `.git` included, so Git
// is started there only through gitguard and only for this repository.
var runWorktrees sync.Map

// runWorktreeOptions reports whether dir is a run's worktree, with the options
// Git needs there.
func runWorktreeOptions(dir string, extraEnv []string) (gitguard.Options, bool) {
	gitRoot, ok := runWorktrees.Load(filepath.Clean(dir))
	if !ok {
		return gitguard.Options{}, false
	}
	return gitguard.Options{
		Env:           append(os.Environ(), extraEnv...),
		RequireLinked: true,
		TrustCommonDir: func(commonDir string) bool {
			want, err := gitCommonDirFor(gitRoot.(string))
			return err == nil && sameDir(want, commonDir)
		},
	}, true
}

// runCheckoutOptions also covers submodules inside a run's worktree. Their own
// config is filtered, and a linked checkout of another repository is refused.
func runCheckoutOptions(dir string, extraEnv []string) (gitguard.Options, bool) {
	root := runWorktreeAround(dir)
	opts, ok := runWorktreeOptions(root, extraEnv)
	if ok && filepath.Clean(dir) != root {
		opts.RequireLinked = false
		opts.TrustCommonDir = func(string) bool { return false }
	}
	return opts, ok
}

// runWorktreeAround returns the run's worktree that contains dir, or dir itself
// when there is none.
func runWorktreeAround(dir string) string {
	for parent := filepath.Clean(dir); ; parent = filepath.Dir(parent) {
		if _, ok := runWorktrees.Load(parent); ok {
			return parent
		}
		if parent == filepath.Dir(parent) {
			return dir
		}
	}
}

func sameDir(a, b string) bool {
	infoA, errA := os.Stat(a)
	infoB, errB := os.Stat(b)
	return errA == nil && errB == nil && os.SameFile(infoA, infoB)
}

// gitCommand prepares Git in dir: a run's worktree, the user's own repository,
// or a directory of the daemon's. The caller runs cmd and then calls finish.
func gitCommand(dir string, extraEnv, args []string) (cmd *exec.Cmd, finish func() error, err error) {
	if opts, ok := runCheckoutOptions(dir, extraEnv); ok {
		if !opts.RequireLinked {
			if !withinModuleRoot(runWorktreeAround(dir), dir) {
				return nil, nil, fmt.Errorf("%w: submodule path %s is outside the task worktree", gitguard.ErrRefused, dir)
			}
			if len(args) > 0 && args[0] == "--git-dir="+dir {
				return gitguard.ReadSubmoduleGitDir(dir, opts, args[1:]...)
			}
		}
		return gitguard.Command(dir, opts, args...)
	}
	cmd = exec.Command("git", append([]string{"-C", dir}, args...)...)
	cmd.Env = append(os.Environ(), extraEnv...)
	// The user's own hooks belong to their checkouts, and `worktree add` makes
	// one. The rest is the daemon's bookkeeping and needs none.
	if !slices.Equal(args[:min(2, len(args))], []string{"worktree", "add"}) {
		cmd.Env = gitguard.HardenedEnv(cmd.Env)
	}
	return cmd, func() error { return nil }, nil
}

// gitConfigValue reads one setting as Git in dir would see it. In a run's
// worktree a value the run set itself does not count.
func gitConfigValue(dir string, extraEnv []string, key string) (string, error) {
	cmd, finish, err := gitCommand(runWorktreeAround(dir), extraEnv, []string{"config", "--get", key})
	if err != nil {
		return "", err
	}
	out, err := cmd.Output()
	return string(out), errors.Join(err, finish())
}
