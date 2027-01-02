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
	kept := stats.retainedBytes(ctx)
	kept["loose"] = d.looseRetentionBytes(ctx, stats.inactiveTaskDirs)
	free, _, known := d.diskSpace()
	d.logger.Info("gc: retention",
		"retained_bytes", kept,
		"free_bytes", free,
		"free_bytes_known", known,
	)
}

func (s *gcStats) retainedBytes(ctx context.Context) map[string]int64 {
	totals := map[string]int64{
		"active": 0, "nested_checkout": 0, "tracked": 0,
		"undetermined": 0, "unpushed_or_dirty": 0, "unrecognized_cache_child": 0,
	}
	paths := make([]string, 0, len(s.retained))
	for path := range s.retained {
		paths = append(paths, path)
	}
	// Descendants sort after their ancestor. Attribute each descendant first
	// and subtract its full size from its closest recorded ancestor.
	slices.Sort(paths)
	covered := make(map[string]int64)
	for _, path := range slices.Backward(paths) {
		if ctx.Err() != nil {
			break
		}
		size, err := dirSizeContext(ctx, path)
		if err != nil {
			break
		}
		totals[s.retained[path]] += max(0, size-covered[path])
		for parent := filepath.Dir(path); parent != path; parent = filepath.Dir(path) {
			if _, recorded := s.retained[parent]; recorded {
				covered[parent] += size
				break
			}
			path = parent
		}
	}
	return totals
}

// looseRetentionBytes measures allocated bytes like du, after the deletion
// decisions have been applied. It never adds a GC candidate.
func (d *Daemon) looseRetentionBytes(ctx context.Context, tasks []string) int64 {
	matcher := newArtifactMatcher(d.cfg.GCArtifactPatterns, nil)
	seen := make(map[inodeKey]struct{})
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
				if physical.valid && physical.ino != 0 && physical.nlink > 1 && info.Mode().IsRegular() {
					key := inodeKey{dev: physical.dev, ino: physical.ino}
					if _, exists := seen[key]; exists {
						return nil
					}
					seen[key] = struct{}{}
				}
				total += physical.allocatedBytes
				return nil
			})
		}
	}
	return total
}
