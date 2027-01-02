package daemon

import (
	"context"
	"os"
	"path/filepath"
	"slices"
)

// keep records a retention decision. Measure paths after quota eviction, so a
// checkout or artifact removed by a later stage does not appear as retained.
func (s *gcStats) keep(path, reason string) {
	if s == nil || s.retained == nil {
		return
	}
	if s.retained[path] == "" {
		s.retained[path] = reason
	}
}

func (s *gcStats) keepCheckout(checkout workdirCheckoutInfo) {
	switch checkout.State {
	case checkoutStateDirty, checkoutStateUnpushed:
		s.keep(checkout.Path, "unpushed_or_dirty")
	case checkoutStateUnknown:
		s.keep(checkout.Path, "undetermined")
	}
}

func (d *Daemon) logGCRetention(ctx context.Context, stats *gcStats) {
	seen := make(map[inodeKey]struct{})
	kept := stats.retainedBytes(ctx, seen)
	kept["loose"] = d.looseRetentionBytes(ctx, stats.inactiveTaskDirs, seen)
	free, _, known := d.diskSpace()
	d.logger.Info("gc: retention",
		"retained_bytes", kept,
		"free_bytes", free,
		"free_bytes_known", known,
	)
}

func (s *gcStats) retainedBytes(ctx context.Context, seen map[inodeKey]struct{}) map[string]int64 {
	totals := map[string]int64{
		"active": 0, "nested_checkout": 0, "tracked": 0,
		"undetermined": 0, "unpushed_or_dirty": 0, "unrecognized_cache_child": 0,
	}
	paths := make([]string, 0, len(s.retained))
	for path := range s.retained {
		paths = append(paths, path)
	}
	// Give more specific decisions precedence. Ancestor walks skip already
	// accounted subtrees, and all paths share a hardlink set.
	slices.Sort(paths)
	for _, path := range slices.Backward(paths) {
		if ctx.Err() != nil {
			break
		}
		size, err := gcDirSize(ctx, path, seen, func(child string) bool {
			return child != path && s.retained[child] != ""
		})
		if err != nil {
			break
		}
		totals[s.retained[path]] += size
	}
	return totals
}

// looseRetentionBytes measures allocated bytes like du, after the deletion
// decisions have been applied. It never adds a GC candidate.
func (d *Daemon) looseRetentionBytes(ctx context.Context, tasks []string, seen map[inodeKey]struct{}) int64 {
	matcher := newArtifactMatcher(d.cfg.GCArtifactPatterns, nil)
	var total int64
	for _, task := range tasks {
		if ctx.Err() != nil {
			break
		}
		if d.isActiveEnvRoot(task) || d.environments.servesFrom(task) {
			continue
		}
		workdir := filepath.Join(task, "workdir")
		info, err := os.Lstat(workdir)
		if err != nil || !info.IsDir() || info.Mode()&linkedDirModes != 0 {
			continue
		}
		if repo, err := containingGitCheckout(task, workdir); err != nil || repo != "" || isBareRepo(workdir) {
			continue
		}
		entries, err := os.ReadDir(workdir)
		if err != nil {
			continue
		}
		for _, entry := range entries {
			if ctx.Err() != nil {
				return total
			}
			path := filepath.Join(workdir, entry.Name())
			if entry.IsDir() {
				if repo, err := containingGitCheckout(workdir, path); err != nil || repo != "" || isBareRepo(path) {
					continue
				}
				_, ambiguous := ambiguousArtifactPatterns[entry.Name()]
				if _, matched := matcher.matchDirectory(task, path, entry); matched && !ambiguous {
					continue
				}
			}
			_ = filepath.WalkDir(path, func(name string, child os.DirEntry, err error) error {
				if ctx.Err() != nil {
					return context.Cause(ctx)
				}
				if err != nil {
					return nil
				}
				info, err := child.Info()
				if err != nil {
					return nil
				}
				if info.Mode()&linkedDirModes != 0 && info.IsDir() {
					return filepath.SkipDir
				}
				if !info.IsDir() && !info.Mode().IsRegular() {
					return nil
				}
				physical := readFilePhysicalMeta(info, name)
				if markGCInode(seen, physical) {
					total += physical.allocatedBytes
				}
				return nil
			})
		}
	}
	return total
}

func countGCInode(seen map[inodeKey]struct{}, info os.FileInfo, path string) bool {
	return seen == nil || markGCInode(seen, readFilePhysicalMeta(info, path))
}

func markGCInode(seen map[inodeKey]struct{}, meta filePhysicalMeta) bool {
	if !meta.valid || meta.ino == 0 || meta.nlink <= 1 {
		return true
	}
	key := inodeKey{dev: meta.dev, ino: meta.ino}
	if _, found := seen[key]; found {
		return false
	}
	seen[key] = struct{}{}
	return true
}
