package gitguard

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/multica-ai/multica/server/internal/daemon/processtree"
)

// The functions below are how the daemon writes its own files into a Git
// directory a run can write. They go through os.Root, so a planted link cannot
// lead outside, and publish by renaming a file they created exclusively, so a
// link planted at the name itself is replaced instead of followed.

func openGitDir(checkout string) (*os.Root, error) {
	repo, err := Resolve(checkout)
	if err != nil {
		return nil, err
	}
	return repo.openGitDir()
}

// ReadFile reads name from the checkout's Git directory.
func ReadFile(checkout, name string) ([]byte, error) {
	root, err := openGitDir(checkout)
	if err != nil {
		return nil, err
	}
	defer root.Close()
	return readRoot(root, name)
}

// WriteFile replaces name in the checkout's Git directory.
func WriteFile(checkout, name string, data []byte, perm os.FileMode) error {
	root, err := openGitDir(checkout)
	if err != nil {
		return err
	}
	defer root.Close()
	return WriteRoot(root, name, data, perm)
}

// RemoveFile removes name from the checkout's Git directory; a missing file is
// not an error.
func RemoveFile(checkout, name string) error {
	root, err := openGitDir(checkout)
	if err != nil {
		return err
	}
	defer root.Close()
	if err := root.Remove(name); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	return nil
}

// EditConfig changes a configuration file in the checkout's Git directory
// under Git's own lock file.
func EditConfig(checkout, name string, edit func([]byte) ([]byte, error)) error {
	root, err := openGitDir(checkout)
	if err != nil {
		return err
	}
	defer root.Close()
	return editConfig(root, name, edit)
}

// WriteRoot replaces name below root, creating its directory when needed.
func WriteRoot(root *os.Root, name string, data []byte, perm os.FileMode) error {
	if dir := filepath.Dir(name); dir != "." {
		if err := root.MkdirAll(dir, 0o755); err != nil {
			return err
		}
	}
	tmp := name + ".multica-" + rand.Text()
	if err := writeExclusive(root, tmp, data, perm); err != nil {
		return err
	}
	if err := root.Rename(tmp, name); err != nil {
		_ = root.Remove(tmp)
		return err
	}
	return nil
}

func readRoot(root *os.Root, name string) ([]byte, error) {
	return readChecked(name, root.Lstat, root.OpenFile)
}

func writeExclusive(root *os.Root, name string, data []byte, perm os.FileMode) error {
	f, err := root.OpenFile(name, os.O_CREATE|os.O_EXCL|os.O_WRONLY, perm)
	if err != nil {
		return err
	}
	_, writeErr := f.Write(data)
	// The umask may have cleared bits the caller needs, such as execute.
	if err := errors.Join(writeErr, f.Chmod(perm), f.Close()); err != nil {
		_ = root.Remove(name)
		return err
	}
	return nil
}

func editConfig(root *os.Root, name string, edit func([]byte) ([]byte, error)) error {
	lock := name + ".lock"
	if err := writeExclusive(root, lock, nil, 0o600); err != nil {
		return fmt.Errorf("lock Git config: %w", err)
	}
	// Once renamed, the lock's name may already belong to another writer.
	owned := true
	defer func() {
		if owned {
			_ = root.Remove(lock)
		}
	}()
	perm := os.FileMode(0o600)
	if info, err := root.Lstat(name); err == nil {
		perm = info.Mode().Perm()
	}
	contents, err := readRoot(root, name)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	updated, err := edit(contents)
	if err != nil || string(updated) == string(contents) {
		return err
	}
	// Write a second exclusive file: the lock could have been swapped for a
	// link since it was created.
	tmp := name + ".multica-" + rand.Text()
	if err := writeExclusive(root, tmp, updated, perm); err != nil {
		return err
	}
	if err := root.Rename(tmp, name); err != nil {
		_ = root.Remove(tmp)
		return err
	}
	owned = false
	return root.Remove(lock)
}

// IsCheckout reports whether dir has a `.git` entry of any kind.
func IsCheckout(dir string) bool {
	_, err := os.Lstat(filepath.Join(dir, ".git"))
	return err == nil
}

// output runs one of this package's own read-only commands.
func output(checkout string, opts Options, args ...string) (string, error) {
	cmd, finish, err := Command(checkout, opts, args...)
	if err != nil {
		return "", err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	out, err := processtree.Output(ctx, cmd, 5*time.Second)
	return string(out), errors.Join(err, finish())
}

// populatedSubmodules lists the checked-out submodules directly inside the
// checkout, read from its index.
func populatedSubmodules(checkout string, opts Options) ([]string, error) {
	out, err := output(checkout, opts, "ls-files", "--stage", "-z")
	if err != nil {
		return nil, err
	}
	var dirs []string
	for _, record := range strings.Split(out, "\x00") {
		meta, rel, _ := strings.Cut(record, "\t")
		if !strings.HasPrefix(meta, "160000 ") {
			continue
		}
		if dir := filepath.Join(checkout, filepath.FromSlash(rel)); IsCheckout(dir) {
			dirs = append(dirs, dir)
		}
	}
	return dirs, nil
}

// DirtySubmodules counts the submodules directly inside the checkout that hold
// uncommitted changes, their own submodules included. `git status` in the
// checkout does not report those, see withoutSubmoduleGit.
func DirtySubmodules(checkout string, opts Options) (int, error) {
	dirs, err := populatedSubmodules(checkout, opts)
	if err != nil {
		return 0, err
	}
	opts.RequireLinked = false // a submodule has a repository of its own
	dirty := 0
	for _, dir := range dirs {
		out, err := output(dir, opts, "status", "--porcelain")
		if err != nil {
			return 0, err
		}
		nested, err := DirtySubmodules(dir, opts)
		if err != nil {
			return 0, err
		}
		if out != "" || nested > 0 {
			dirty++
		}
	}
	return dirty, nil
}

// checkSubmodules refuses a checkout with a populated submodule whose own
// configuration holds more than plain settings.
func (r Repo) checkSubmodules(opts Options) error {
	dirs, err := populatedSubmodules(r.WorkTree, opts)
	if err != nil {
		return err
	}
	for _, dir := range dirs {
		sub, err := Resolve(dir)
		if err != nil {
			return err
		}
		scratch, err := os.MkdirTemp("", "multica-gitguard-*")
		if err != nil {
			return err
		}
		entries, err := (&shadow{scratch: scratch}).read(filepath.Join(sub.CommonDir, "config"))
		_ = os.RemoveAll(scratch)
		if err != nil {
			return err
		}
		for _, e := range entries {
			// Git writes both of these when it sets a submodule up.
			if !allowed(e, false) && !strings.HasPrefix(e.key, "submodule.") && e.key != "core.worktree" && e.key != "core.bare" {
				return refuse("submodule %s sets %s", dir, e.key)
			}
		}
		if err := sub.checkSubmodules(Options{Env: opts.Env}); err != nil {
			return err
		}
	}
	return nil
}
