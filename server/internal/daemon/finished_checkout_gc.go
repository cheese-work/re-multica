package daemon

import (
	"context"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"time"
)

const finishedCheckoutLogBudget = 5 * time.Second

// logFinishedCheckoutEstimate measures Git candidates for a subsequent
// release policy. The measurement never changes a checkout or its tracking
// refs, and does not establish that the filesystem is safe to remove.
func (d *Daemon) logFinishedCheckoutEstimate(ctx context.Context, root string, repos []RepoData, log *slog.Logger) {
	switch os.Getenv("MULTICA_GC_FINISHED_CHECKOUTS") {
	case "", "log":
	default:
		return
	}
	release, ok := d.reserveEnvRootForGC(root)
	if !ok {
		return
	}
	defer release()

	ctx, cancel := context.WithTimeout(ctx, finishedCheckoutLogBudget)
	defer cancel()
	origins := make(map[string]struct{}, len(repos))
	for _, repo := range repos {
		if strings.HasPrefix(repo.URL, "https://github.com/") {
			origins[repo.URL] = struct{}{}
		}
	}
	before, candidates, err := estimateFinishedCheckouts(ctx, root, origins)
	if err != nil {
		log.Debug("gc: finished checkout estimate unavailable", "error", err)
		return
	}
	log.Info("gc: finished checkout estimate",
		"logical_bytes_before", before,
		"git_candidate_bytes", candidates,
		"projected_logical_bytes_retained", before-candidates)
}

func estimateFinishedCheckouts(ctx context.Context, root string, origins map[string]struct{}) (before, candidates int64, err error) {
	workdir := filepath.Join(root, "workdir")
	for _, dir := range []string{root, workdir} {
		info, err := os.Lstat(dir)
		if err != nil {
			return 0, 0, err
		}
		if !info.IsDir() || info.Mode()&linkedDirModes != 0 {
			return 0, 0, errors.New("finished checkout estimate requires a regular workdir")
		}
	}
	entries, err := os.ReadDir(workdir)
	if err != nil {
		return 0, 0, err
	}
	sizes := make(map[string]int64)
	disqualified := make(map[string]bool)
	err = filepath.WalkDir(root, func(path string, entry os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		rel, err := filepath.Rel(workdir, path)
		if err != nil {
			return err
		}
		top, _, _ := strings.Cut(rel, string(filepath.Separator))
		if entry.Type()&linkedDirModes != 0 {
			disqualified[top] = true
			if entry.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		if !entry.Type().IsRegular() {
			return nil
		}
		info, err := entry.Info()
		if err != nil {
			return err
		}
		before += info.Size()
		sizes[top] += info.Size()
		return nil
	})
	if err != nil {
		return 0, 0, err
	}

	// CLI-managed repository checkouts are immediate children of workdir.
	// Count only standalone clones, whose Git objects are inside the checkout.
	for _, entry := range entries {
		if !entry.IsDir() || disqualified[entry.Name()] {
			continue
		}
		checkout := filepath.Join(workdir, entry.Name())
		meta := filepath.Join(checkout, ".git")
		info, err := os.Lstat(meta)
		if err != nil || !info.IsDir() {
			continue
		}
		if _, err := os.Lstat(filepath.Join(meta, "objects", "info", "alternates")); !errors.Is(err, os.ErrNotExist) {
			continue
		}
		if _, err := os.Lstat(filepath.Join(meta, "worktrees")); !errors.Is(err, os.ErrNotExist) {
			continue
		}
		// Use the same protected status and live-origin history checks as
		// GC. Ignore no content in this first, conservative estimate.
		budget := maxNestedGitScanEntries
		if state := inspectRepoGitStateWithOrigins(ctx, checkout, &budget, checkout, origins); state.isCleanAndPushed() {
			candidates += sizes[entry.Name()]
		}
		if ctx.Err() != nil {
			return 0, 0, ctx.Err()
		}
	}
	return before, candidates, nil
}
