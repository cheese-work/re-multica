package daemon

import (
	"context"
	"errors"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/multica-ai/multica/server/internal/featureflags"
)

const finishedCheckoutLogBudget = 5 * time.Second

func finishedCheckoutSwitchState() featureflags.State {
	switch os.Getenv("MULTICA_GC_FINISHED_CHECKOUTS") {
	case "", "log":
		return featureflags.LogOnly
	default:
		return featureflags.Off
	}
}

// logFinishedCheckoutEstimate measures Git candidates for a subsequent
// release policy. The measurement never changes a checkout or its tracking
// refs, and does not establish that the filesystem is safe to remove.
func (d *Daemon) logFinishedCheckoutEstimate(ctx context.Context, root string, repos []RepoData, log *slog.Logger) {
	if finishedCheckoutSwitchState() != featureflags.LogOnly {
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
	report, err := estimateFinishedCheckouts(ctx, root, origins)
	if err != nil {
		log.Debug("gc: finished checkout estimate unavailable", "error", err)
		return
	}
	log.Info("gc: finished checkout estimate",
		"logical_bytes_before", report.logical,
		"allocated_bytes_before", report.allocated,
		"estimated_reclaimable_bytes", report.reclaimable,
		"projected_allocated_bytes_retained", report.allocated-report.reclaimable,
		"allocated_bytes_kept_by_reason", report.kept,
		"ignored_top_level_logical_bytes", report.ignoredFolders,
		"ignored_scan_failures", report.ignoredScanFailures)
}

type finishedCheckoutInspection struct {
	ignored   bool
	submodule bool
}

type finishedRunFootprint struct {
	logical, allocated, reclaimable int64
	kept, ignoredFolders            map[string]int64
	ignoredScanFailures             int
}

type finishedRunHardlinks struct {
	size           int64
	expected, seen uint64
	trees          map[string]struct{}
}

func estimateFinishedCheckouts(ctx context.Context, root string, origins map[string]struct{}) (finishedRunFootprint, error) {
	return estimateFinishedCheckoutsWithWalk(ctx, root, origins, filepath.WalkDir)
}

func estimateFinishedCheckoutsWithWalk(ctx context.Context, root string, origins map[string]struct{}, walk func(string, fs.WalkDirFunc) error) (finishedRunFootprint, error) {
	var report finishedRunFootprint
	workdir := filepath.Join(root, "workdir")
	for _, dir := range []string{root, workdir} {
		info, err := os.Lstat(dir)
		if err != nil {
			return report, err
		}
		if !info.IsDir() || info.Mode()&linkedDirModes != 0 {
			return report, errors.New("finished checkout estimate requires a regular workdir")
		}
	}
	entries, err := os.ReadDir(workdir)
	if err != nil {
		return report, err
	}
	sizes := make(map[string]int64)
	fileSizes := make(map[string]map[string]int64)
	linked := make(map[inodeKey]*finishedRunHardlinks)
	disqualified := make(map[string]bool)
	unknownBytes := int64(0)
	visited := 0
	err = walk(root, func(path string, entry os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		visited++
		if visited > maxDiskUsageEntriesPerTask {
			return errors.New("finished checkout estimate exceeded walk limit")
		}
		rel, err := filepath.Rel(workdir, path)
		if err != nil {
			return err
		}
		top, child, _ := strings.Cut(rel, string(filepath.Separator))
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
		// A transient file may disappear after the directory was read.
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		if err != nil {
			return err
		}
		report.logical += info.Size()
		if top != ".." && strings.ContainsRune(child, filepath.Separator) {
			if fileSizes[top] == nil {
				fileSizes[top] = make(map[string]int64)
			}
			fileSizes[top][child] = info.Size()
		}
		meta := readFilePhysicalMeta(info, path)
		switch {
		case !meta.valid || meta.nlink == 0:
			unknownBytes += meta.allocatedBytes
		case meta.nlink == 1:
			sizes[top] += meta.allocatedBytes
		default:
			key := inodeKey{dev: meta.dev, ino: meta.ino}
			rec := linked[key]
			if rec == nil {
				rec = &finishedRunHardlinks{size: meta.allocatedBytes, expected: meta.nlink, trees: make(map[string]struct{})}
				linked[key] = rec
			}
			rec.seen++
			rec.trees[top] = struct{}{}
		}
		return nil
	})
	if err != nil {
		return finishedRunFootprint{}, err
	}

	reasons := make(map[string]string)
	var ignoredCandidates []string
	report.kept = make(map[string]int64)
	report.ignoredFolders = make(map[string]int64)
	for _, entry := range entries {
		if err := ctx.Err(); err != nil {
			return finishedRunFootprint{}, err
		}
		if !entry.IsDir() {
			continue
		}
		name := entry.Name()
		checkout := filepath.Join(workdir, name)
		reason := finishedCheckoutRetentionReason(ctx, checkout, disqualified[name], origins)
		reasons[name] = reason
		if reason == "ignored" || reason == "linked_path" || reason == "linked_checkout" {
			ignoredCandidates = append(ignoredCandidates, name)
		}
	}
	if err := ctx.Err(); err != nil {
		return finishedRunFootprint{}, err
	}

	report.add("unknown_file_identity", unknownBytes)
	for tree, size := range sizes {
		report.add(finishedTreeReason(reasons, tree), size)
	}
	for _, rec := range linked {
		reason := "shared_hardlinks"
		if rec.seen == rec.expected {
			first := true
			for tree := range rec.trees {
				treeReason := finishedTreeReason(reasons, tree)
				if first {
					reason, first = treeReason, false
				} else if reason != treeReason {
					reason = "shared_hardlinks"
					break
				}
			}
		}
		report.add(reason, rec.size)
	}
	// Keep the core estimate if the optional breakdown runs out of time.
	for _, name := range ignoredCandidates {
		if ctx.Err() != nil {
			report.ignoredScanFailures++
			continue
		}
		report.countIgnoredFiles(ctx, filepath.Join(workdir, name), fileSizes[name])
	}
	return report, nil
}

// Enumerate ignored files without directory collapsing. Use the sizes
// recorded by the no-follow walk, so a symlink has no target bytes and a
// tracked sibling never contributes to its ignored directory total.
func (r *finishedRunFootprint) countIgnoredFiles(ctx context.Context, checkout string, fileSizes map[string]int64) {
	paths, err := runGitGCReadOnlyCommandContext(ctx, checkout, "ls-files",
		"--others", "--ignored", "--exclude-standard", "-z")
	if err != nil {
		r.ignoredScanFailures++
		return
	}
	ignoredDirs := make(map[string]struct{})
	for _, path := range strings.Split(paths, "\x00") {
		rel := filepath.FromSlash(strings.TrimSuffix(path, "/"))
		if !filepath.IsLocal(rel) || rel == "." {
			continue
		}
		if strings.HasSuffix(path, "/") {
			// Git emits an ignored embedded repository as a single directory.
			ignoredDirs[rel] = struct{}{}
		} else if folder, _, nested := strings.Cut(path, "/"); nested {
			r.ignoredFolders[folder] += fileSizes[rel]
		}
	}
	if len(ignoredDirs) == 0 {
		return
	}
	for path, size := range fileSizes {
		for dir := filepath.Dir(path); dir != "."; dir = filepath.Dir(dir) {
			if _, ignored := ignoredDirs[dir]; ignored {
				folder, _, _ := strings.Cut(path, string(filepath.Separator))
				r.ignoredFolders[folder] += size
				break
			}
		}
	}
}

func finishedTreeReason(reasons map[string]string, tree string) string {
	if reason, ok := reasons[tree]; ok {
		return reason
	}
	return "outside_checkout"
}

func (r *finishedRunFootprint) add(reason string, bytes int64) {
	if bytes == 0 {
		return
	}
	r.allocated += bytes
	if reason == "" {
		r.reclaimable += bytes
	} else {
		r.kept[reason] += bytes
	}
}

func finishedCheckoutRetentionReason(ctx context.Context, checkout string, linkedPath bool, origins map[string]struct{}) string {
	meta := filepath.Join(checkout, ".git")
	info, err := os.Lstat(meta)
	switch {
	case errors.Is(err, os.ErrNotExist):
		return "outside_checkout"
	case err != nil:
		return "unknown"
	case linkedPath:
		return "linked_path"
	case !info.IsDir():
		return "linked_checkout"
	}
	if _, err := os.Lstat(filepath.Join(meta, "objects", "info", "alternates")); !errors.Is(err, os.ErrNotExist) {
		return "alternate_objects"
	}
	if _, err := os.Lstat(filepath.Join(meta, "worktrees")); !errors.Is(err, os.ErrNotExist) {
		return "linked_worktrees"
	}
	budget := maxNestedGitScanEntries
	var inspection finishedCheckoutInspection
	state := inspectRepoGitStateWithOrigins(ctx, checkout, &budget, checkout, origins, &inspection)
	switch {
	case inspection.ignored:
		return "ignored"
	case inspection.submodule:
		return "submodule"
	case state.isCleanAndPushed():
		return ""
	default:
		return state.String()
	}
}
