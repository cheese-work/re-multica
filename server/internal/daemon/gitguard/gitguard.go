// Package gitguard is the only way the daemon may start Git in a folder an
// agent run can write.
//
// A run owns the files Git trusts most: the `.git` file that names the
// repository, a linked worktree's `config.worktree`, and all of an isolated
// checkout's `.git`. Many configuration keys name a program (core.fsmonitor,
// core.hooksPath, filter.*.clean, ...), so plain `git -C <checkout> status`
// would let the run choose what the daemon executes outside the sandbox.
//
// Command therefore never lets Git discover or read any of that:
//
//   - The repository is resolved here and must be registered for the checkout
//     (Resolve); GIT_DIR, GIT_COMMON_DIR and GIT_WORK_TREE pin the result.
//   - GIT_COMMON_DIR is a private directory of links to the real one, except
//     for `config`, which is a filtered copy. Git reads the copy, so replacing
//     the original between the check and the use changes nothing.
//   - Hooks and the other fixed program settings are switched off per command.
//
// Windows has no unprivileged symlinks (and no sandbox), so there the private
// directory is skipped and only the pins and the fixed settings apply.
package gitguard

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
)

// ErrRefused marks a checkout whose Git metadata is not what the daemon
// expects. Git is not started for it.
var ErrRefused = errors.New("refusing to run git in this checkout")

func refuse(format string, args ...any) error {
	return fmt.Errorf("%w: %s", ErrRefused, fmt.Sprintf(format, args...))
}

// Options adjusts Command for one caller.
type Options struct {
	// Env is the base environment; nil means the daemon's own.
	Env []string
	// TrustCommonDir reports whether a linked worktree's shared repository is
	// one the daemon knows. When set, any other repository is refused and the
	// known one's configuration is used as it is. When nil, the shared
	// configuration is filtered like the checkout's own.
	TrustCommonDir func(commonDir string) bool
	// RequireLinked refuses a checkout that is not a linked worktree. Set it
	// when the daemon made one there: a repository of the run's own in its
	// place would otherwise pass, as TrustCommonDir has nothing to judge.
	RequireLinked bool
	// KnownRemote reports whether the daemon itself was given this remote URL.
	// Any other local path in a configuration the run can write is dropped:
	// fetching from it would start Git in a repository of the run's choice.
	KnownRemote func(url string) bool
}

// linkedNames are the entries of a common directory Git needs besides config.
// Hooks are left out on purpose.
var linkedNames = []string{
	"HEAD", "objects", "refs", "logs", "packed-refs", "info", "worktrees",
	"shallow", "reftable", "modules", "lfs", "rr-cache",
}

// Command prepares `git -C dir args...` for the checkout at dir. The caller
// runs cmd and then calls finish exactly once, whether or not cmd succeeded:
// it stores the configuration changes Git made and removes the private files.
func Command(dir string, opts Options, args ...string) (cmd *exec.Cmd, finish func() error, err error) {
	repo, err := Resolve(dir)
	if err != nil {
		return nil, nil, err
	}
	return command(repo, opts, args)
}

// ReadSubmoduleGitDir prepares a read-only command on detached Git metadata
// inside a run's checkout. The caller supplies a directory it has already
// checked is inside that checkout. There is no separate common directory.
func ReadSubmoduleGitDir(dir string, opts Options, args ...string) (*exec.Cmd, func() error, error) {
	// Only object and configuration queries need to inspect detached metadata.
	if len(args) == 0 || (args[0] != "rev-parse" && args[0] != "ls-tree" &&
		!(args[0] == "config" && len(args) == 5 && strings.HasPrefix(args[1], "--blob=") &&
			args[2] == "--null" && args[3] == "--get-regexp") &&
		!slices.Equal(args, []string{"config", "--local", "--get", "remote.origin.url"})) {
		return nil, nil, refuse("unsupported read of submodule Git directory")
	}
	if err := CheckRepository(dir); err != nil {
		return nil, nil, err
	}
	return command(Repo{WorkTree: dir, GitDir: dir, CommonDir: dir}, opts, args)
}

func command(repo Repo, opts Options, args []string) (cmd *exec.Cmd, finish func() error, err error) {
	if opts.RequireLinked && !repo.Linked {
		return nil, nil, refuse("%s is no longer a linked worktree", repo.WorkTree)
	}
	trusted := false
	if repo.Linked && opts.TrustCommonDir != nil {
		if trusted = opts.TrustCommonDir(repo.CommonDir); !trusted {
			return nil, nil, refuse("%s belongs to an unknown repository at %s", repo.WorkTree, repo.CommonDir)
		}
	}
	if err := repo.checkLinks(); err != nil {
		return nil, nil, err
	}
	args = withoutSubmoduleGit(args)
	if stagesSubmodules(args) {
		if err := repo.checkSubmodules(opts); err != nil {
			return nil, nil, err
		}
	}

	env := opts.Env
	if env == nil {
		env = os.Environ()
	}
	pins := []string{"GIT_DIR=" + repo.GitDir, "GIT_WORK_TREE=" + repo.WorkTree}
	finish = func() error { return nil }
	if runtime.GOOS != "windows" {
		shadow, err := newShadow(repo, trusted, opts.KnownRemote)
		if err != nil {
			return nil, nil, err
		}
		pins = append(pins, "GIT_COMMON_DIR="+shadow.dir)
		finish = shadow.finish
	}

	cmd = exec.Command("git", append([]string{"-C", repo.WorkTree}, args...)...)
	// The daemon can outlive the directory it was started in.
	cmd.Dir = filepath.VolumeName(os.TempDir()) + string(os.PathSeparator)
	cmd.Env = append(HardenedEnv(env), pins...)
	return cmd, finish, nil
}

// fixedConfig switches off what Git would start by itself. Command-scope
// configuration wins over every file.
var fixedConfig = [][2]string{
	{"core.hooksPath", "/dev/null"},
	{"core.fsmonitor", "false"},
	{"protocol.ext.allow", "never"},
	// Background maintenance would outlive the private directory.
	{"maintenance.auto", "false"},
	{"gc.auto", "0"},
	{"submodule.recurse", "false"},
	{"fetch.recurseSubmodules", "false"},
}

// HardenedEnv returns env with fixedConfig added and any inherited repository
// location removed. Git in a daemon-owned repository needs it as well when the
// command also touches a run's worktree entry, as `git worktree add` does.
func HardenedEnv(env []string) []string {
	out := make([]string, 0, len(env)+2*len(fixedConfig)+4)
	count := 0
	for _, kv := range env {
		name, value, _ := strings.Cut(kv, "=")
		switch strings.ToUpper(name) {
		case "GIT_DIR", "GIT_WORK_TREE", "GIT_COMMON_DIR", "GIT_OBJECT_DIRECTORY",
			"GIT_ALTERNATE_OBJECT_DIRECTORIES", "GIT_NAMESPACE", "GIT_CONFIG":
			continue
		case "GIT_CONFIG_COUNT":
			// The last entry wins, as in os/exec.
			if n, err := strconv.Atoi(value); err == nil {
				count = n
			}
			continue
		}
		out = append(out, kv)
	}
	for i, kv := range fixedConfig {
		n := strconv.Itoa(count + i)
		out = append(out, "GIT_CONFIG_KEY_"+n+"="+kv[0], "GIT_CONFIG_VALUE_"+n+"="+kv[1])
	}
	return append(out, "GIT_CONFIG_COUNT="+strconv.Itoa(count+len(fixedConfig)))
}

// subcommand returns the index of the Git subcommand in args, or -1.
func subcommand(args []string) int {
	for i := 0; i < len(args); i++ {
		if args[i] == "-c" {
			i++
		} else if !strings.HasPrefix(args[i], "-") {
			return i
		}
	}
	return -1
}

// withoutSubmoduleGit changes commands that would start a second Git inside a
// populated submodule. That Git reads the submodule's own configuration, which
// the run controls. A submodule at another commit is still reported; callers
// that care about changes inside one inspect it as a checkout of its own.
func withoutSubmoduleGit(args []string) []string {
	at := subcommand(args)
	if at < 0 {
		return args
	}
	var flag string
	switch args[at] {
	case "status", "diff":
		flag = "--ignore-submodules=dirty"
	case "fetch":
		flag = "--no-recurse-submodules"
	case "checkout":
		// Otherwise checkout ends by listing local changes, submodules included.
		flag = "--quiet"
	default:
		return args
	}
	out := append([]string(nil), args[:at+1]...)
	out = append(out, flag)
	options := true
	for _, arg := range args[at+1:] {
		options = options && arg != "--"
		if options && strings.HasPrefix(arg, "--ignore-submodules") {
			continue
		}
		out = append(out, arg)
	}
	return out
}

// stagesSubmodules reports whether args inspect submodules with no option to
// turn that off, so the submodules themselves have to be checked first.
func stagesSubmodules(args []string) bool {
	at := subcommand(args)
	return at >= 0 && (args[at] == "add" || args[at] == "commit")
}
