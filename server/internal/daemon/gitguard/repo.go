package gitguard

import (
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
)

// Repo is where the Git metadata of one checkout really is.
type Repo struct {
	WorkTree  string // the checkout, symlinks resolved
	GitDir    string // its private Git directory
	CommonDir string // the repository; equal to GitDir unless Linked
	Linked    bool   // a linked worktree of CommonDir
}

// maxMetadataFile bounds the run-written files read into memory.
const maxMetadataFile = 4 << 20

// Resolve finds the repository of the checkout at dir without running Git.
//
// A `.git` file is only a claim. It is accepted when the repository it names
// has registered exactly this checkout under worktrees/, or, for a submodule,
// when it stays inside the Git directory of the checkout around it.
func Resolve(dir string) (Repo, error) {
	abs, err := filepath.Abs(dir)
	if err != nil {
		return Repo{}, err
	}
	info, err := os.Lstat(abs)
	if err != nil {
		return Repo{}, err
	}
	if !info.IsDir() {
		return Repo{}, refuse("%s is not a directory", dir)
	}
	worktree, err := filepath.EvalSymlinks(abs)
	if err != nil {
		return Repo{}, err
	}
	dotGit := filepath.Join(worktree, ".git")
	info, err = os.Lstat(dotGit)
	if err != nil {
		return Repo{}, err
	}
	if info.IsDir() {
		return Repo{WorkTree: worktree, GitDir: dotGit, CommonDir: dotGit}, nil
	}
	data, err := readRegular(dotGit)
	if err != nil {
		return Repo{}, err
	}
	target, ok := strings.CutPrefix(strings.TrimSpace(string(data)), "gitdir:")
	if !ok {
		return Repo{}, refuse("%s is not a git file", dotGit)
	}
	gitDir, err := realDir(joinPath(worktree, target))
	if err != nil {
		return Repo{}, err
	}
	if filepath.Base(filepath.Dir(gitDir)) != "worktrees" {
		return resolveSubmodule(worktree, gitDir)
	}
	common := filepath.Dir(filepath.Dir(gitDir))
	back, err := readRegular(filepath.Join(gitDir, "gitdir"))
	if err != nil {
		return Repo{}, err
	}
	if owner := joinPath(gitDir, string(back)); !samePath(owner, dotGit) {
		return Repo{}, refuse("%s names %s, which is registered for %s", dotGit, gitDir, owner)
	}
	rel, err := readRegular(filepath.Join(gitDir, "commondir"))
	if err != nil {
		return Repo{}, err
	}
	if named := joinPath(gitDir, string(rel)); !samePath(named, common) {
		return Repo{}, refuse("%s names %s as its repository", gitDir, named)
	}
	return Repo{WorkTree: worktree, GitDir: gitDir, CommonDir: common, Linked: true}, nil
}

func resolveSubmodule(worktree, gitDir string) (Repo, error) {
	for dir := filepath.Dir(worktree); dir != filepath.Dir(dir); dir = filepath.Dir(dir) {
		if _, err := os.Lstat(filepath.Join(dir, ".git")); err != nil {
			continue
		}
		parent, err := Resolve(dir)
		if err != nil {
			return Repo{}, err
		}
		if !strings.HasPrefix(gitDir, filepath.Join(parent.GitDir, "modules")+string(filepath.Separator)) {
			break
		}
		return Repo{WorkTree: worktree, GitDir: gitDir, CommonDir: gitDir}, nil
	}
	return Repo{}, refuse("%s names %s, which is neither a worktree entry nor its submodule directory", worktree, gitDir)
}

// CheckRepository refuses a shared repository in which a run planted a symlink
// Git would write through. Runs can write parts of the daemon's shared clones,
// so this comes before any Git command in one.
func CheckRepository(dir string) error {
	for _, name := range []string{"objects", "refs", "logs", "worktrees"} {
		path := filepath.Join(dir, name)
		if info, err := os.Lstat(path); err == nil && !info.IsDir() {
			return refuse("%s is not a directory", path)
		}
	}
	return checkLinks(dir)
}

func (r Repo) checkLinks() error {
	if r.Linked {
		if err := CheckRepository(r.CommonDir); err != nil {
			return err
		}
	}
	return checkLinks(r.GitDir)
}

// checkLinks looks where Git creates files. It never makes a symlink there
// itself, so any it finds was planted.
func checkLinks(gitDir string) error {
	for _, name := range []string{".", "info", "objects", "objects/info"} {
		dir := filepath.Join(gitDir, name)
		entries, err := os.ReadDir(dir)
		if err != nil && !errors.Is(err, fs.ErrNotExist) {
			return err
		}
		for _, entry := range entries {
			if entry.Type()&fs.ModeSymlink != 0 {
				return refuse("%s is a symlink", filepath.Join(dir, entry.Name()))
			}
		}
	}
	for _, name := range []string{"refs", "logs"} {
		err := filepath.WalkDir(filepath.Join(gitDir, name), func(path string, entry fs.DirEntry, err error) error {
			if errors.Is(err, fs.ErrNotExist) {
				return nil // Git removes refs while this walks.
			}
			if err != nil {
				return err
			}
			if entry.Type()&fs.ModeSymlink != 0 {
				return refuse("%s is a symlink", path)
			}
			return nil
		})
		if err != nil {
			return err
		}
	}
	return nil
}

// DefaultBranch returns the branch the repository's own HEAD names, or "".
func (r Repo) DefaultBranch() string {
	data, err := readRegular(filepath.Join(r.CommonDir, "HEAD"))
	if err != nil {
		return ""
	}
	branch, ok := strings.CutPrefix(strings.TrimSpace(string(data)), "ref: refs/heads/")
	if !ok || strings.ContainsAny(branch, " \n") {
		return ""
	}
	return branch
}

// openGitDir opens the checkout's Git directory so that nothing reached
// through it can leave the repository.
func (r Repo) openGitDir() (*os.Root, error) {
	base := r.WorkTree
	if r.Linked {
		base = r.CommonDir
	}
	rel, err := filepath.Rel(base, r.GitDir)
	if err != nil || !filepath.IsLocal(rel) {
		return os.OpenRoot(r.GitDir) // a submodule
	}
	root, err := os.OpenRoot(base)
	if err != nil {
		return nil, err
	}
	defer root.Close()
	return root.OpenRoot(rel)
}

// ObjectAlternates reads the local alternate object directories Git will use.
func ObjectAlternates(objectDir string) ([]string, error) {
	data, err := readRegular(filepath.Join(objectDir, "info", "alternates"))
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var paths []string
	for _, line := range strings.Split(string(data), "\n") {
		line = strings.TrimSuffix(line, "\r")
		if line == "" || line[0] == '#' {
			continue
		}
		if line[0] == '"' {
			line, err = strconv.Unquote(line)
			if err != nil {
				return nil, refuse("invalid alternate object path in %s", objectDir)
			}
		}
		if !filepath.IsAbs(line) {
			line = filepath.Join(objectDir, line)
		}
		paths = append(paths, line)
	}
	return paths, nil
}

// readRegular reads a small regular file.
func readRegular(path string) ([]byte, error) {
	return readChecked(path, os.Lstat, os.OpenFile)
}

// readChecked never follows a link and never blocks on a planted FIFO, also
// when the file is swapped between the check and the open.
func readChecked(path string, lstat func(string) (fs.FileInfo, error), open func(string, int, fs.FileMode) (*os.File, error)) ([]byte, error) {
	// Git replaces these files by renaming, so a swap is usually harmless.
	for range 5 {
		before, err := lstat(path)
		if err != nil {
			return nil, err
		}
		if !before.Mode().IsRegular() || before.Size() > maxMetadataFile {
			return nil, refuse("%s is not a small regular file", path)
		}
		f, err := open(path, os.O_RDONLY|syscall.O_NONBLOCK, 0)
		if err != nil {
			return nil, err
		}
		after, err := f.Stat()
		if err != nil || !os.SameFile(before, after) {
			f.Close()
			continue
		}
		defer f.Close()
		return io.ReadAll(io.LimitReader(f, maxMetadataFile))
	}
	return nil, refuse("%s keeps changing", path)
}

// realDir returns path with symlinks in its parents resolved, and refuses a
// link in the last two components: worktrees/ and the entry in it.
func realDir(path string) (string, error) {
	parent, name := filepath.Split(path)
	parent = filepath.Clean(parent)
	for _, p := range []string{parent, path} {
		info, err := os.Lstat(p)
		if err != nil {
			return "", err
		}
		if !info.IsDir() {
			return "", refuse("%s is not a directory", p)
		}
	}
	resolved, err := filepath.EvalSymlinks(parent)
	if err != nil {
		return "", err
	}
	return filepath.Join(resolved, name), nil
}

// joinPath resolves a path Git recorded, which may be relative to base.
func joinPath(base, path string) string {
	path = filepath.FromSlash(strings.TrimSpace(path))
	if !filepath.IsAbs(path) {
		path = filepath.Join(base, path)
	}
	return filepath.Clean(path)
}

// samePath compares two paths after resolving their directories. The last
// component is compared as written, so a link there never counts as equal.
func samePath(a, b string) bool {
	resolve := func(p string) string {
		if dir, err := filepath.EvalSymlinks(filepath.Dir(p)); err == nil {
			return filepath.Join(dir, filepath.Base(p))
		}
		return p
	}
	return resolve(a) == resolve(b)
}
