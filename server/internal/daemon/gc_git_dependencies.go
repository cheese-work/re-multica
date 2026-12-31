package daemon

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/multica-ai/multica/server/internal/daemon/gitguard"
)

// protectArtifactGitDependencies keeps cache children used by checkouts
// elsewhere in this cache. A dependency inside its own checkout is already
// covered by the checkout boundary and need not protect that child's siblings.
func protectArtifactGitDependencies(ctx context.Context, root string, protected map[string]struct{}) error {
	realRoot, err := filepath.EvalSymlinks(root)
	if err != nil {
		return err
	}
	protect := func(base, path, checkout string) error {
		if isPathWithin(checkout, path) {
			return nil
		}
		if isPathWithin(path, base) {
			return fmt.Errorf("git storage %s contains the artifact", path)
		}
		if rel, err := filepath.Rel(base, path); err == nil && filepath.IsLocal(rel) {
			child, _, _ := strings.Cut(rel, string(filepath.Separator))
			protected[filepath.Join(root, child)] = struct{}{}
		}
		return nil
	}

	return filepath.WalkDir(root, func(path string, entry os.DirEntry, err error) error {
		if ctx.Err() != nil {
			return context.Cause(ctx)
		}
		if err != nil {
			return err
		}
		var checkout, realCheckout, commonDir string
		if entry.Name() == ".git" {
			checkout = filepath.Dir(path)
			repo, err := gitguard.Resolve(checkout)
			if err != nil {
				return err
			}
			realCheckout, commonDir = repo.WorkTree, repo.CommonDir
			for _, dir := range []string{repo.GitDir, commonDir} {
				if err := protect(realRoot, dir, realCheckout); err != nil {
					return err
				}
			}
		} else if entry.IsDir() {
			info, err := entry.Info()
			if err != nil {
				return err
			}
			if info.Mode()&linkedDirModes != 0 {
				return filepath.SkipDir
			}
			if !isBareRepo(path) {
				// Preserve worktree registrations even when the bare
				// repository's object storage is damaged or missing.
				if entry.Name() == "worktrees" {
					gitDir := filepath.Dir(path)
					if _, err := os.Lstat(filepath.Join(gitDir, "HEAD")); err == nil {
						return protect(root, gitDir, "")
					} else if !os.IsNotExist(err) {
						return err
					}
				}
				return nil
			}
			checkout = path
			commonDir, err = filepath.EvalSymlinks(path)
			if err != nil {
				return err
			}
			realCheckout = commonDir
		} else {
			return nil
		}

		seen := make(map[string]struct{})
		pending := []string{filepath.Join(commonDir, "objects")}
		for len(pending) > 0 {
			if ctx.Err() != nil {
				return context.Cause(ctx)
			}
			objectDir := pending[len(pending)-1]
			pending = pending[:len(pending)-1]
			if err := protect(root, objectDir, checkout); err != nil {
				return err
			}
			realDir, err := filepath.EvalSymlinks(objectDir)
			if err != nil {
				return err
			}
			if err := protect(realRoot, realDir, realCheckout); err != nil {
				return err
			}
			if _, ok := seen[realDir]; ok {
				continue
			}
			seen[realDir] = struct{}{}
			alternates, err := gitguard.ObjectAlternates(realDir)
			if err != nil {
				return err
			}
			pending = append(pending, alternates...)
		}
		if entry.IsDir() {
			return filepath.SkipDir
		}
		return nil
	})
}
