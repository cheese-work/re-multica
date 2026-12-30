package daemon

import (
	"context"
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
		"undetermined": 0, "unpushed_or_dirty": 0,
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
